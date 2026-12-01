<script setup>
import { computed, onMounted, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { api } from '../api'
import { fmtFull, fmtSize } from '../format'
import { logout, session } from '../session'
import MailboxAccessPanel from './MailboxAccessPanel.vue'

const router = useRouter()
const tab = ref('overview')
const overview = ref(null)
const domains = ref([])
const mailboxes = ref([])
const managedBox = ref(null)
const ownGrants = ref([])
const aliases = ref([])
const updatingAlias = ref(false)
const queue = ref([])
const dns = ref(null)
const error = ref('')
const message = ref('')
const domainName = ref('')
const box = ref({ domain_id: '', local_part: '', display_name: '', password: '', quota_mb: 1024 })
const adminForm = ref({ domain_id: '', local_part: '', display_name: '', password: '' })
const alias = ref({ domain_id: '', source: '', destinations: '' })
const admins = computed(() => mailboxes.value.filter((item) => item.is_admin))
const nav = [
  ['overview', '概览'],
  ['domains', '域名'],
  ['boxes', '邮箱'],
  ['admins', '管理员'],
  ['aliases', '别名'],
  ['queue', '发送队列'],
]

async function load() {
  error.value = ''
  const [ov, domainData, boxData, aliasData, queueData, access] = await Promise.all([
    api('/api/admin/overview'),
    api('/api/admin/domains'),
    api('/api/admin/mailboxes'),
    api('/api/admin/aliases'),
    api('/api/admin/queue'),
    api('/api/admin/mailboxes/' + session.user.id + '/access'),
  ])
  overview.value = ov
  domains.value = domainData.items
  mailboxes.value = boxData.items
  ownGrants.value = access.mailbox_ids
  aliases.value = aliasData.items
  queue.value = queueData.items
  if (!box.value.domain_id && domains.value[0]) box.value.domain_id = domains.value[0].id
  if (!adminForm.value.domain_id && domains.value[0]) adminForm.value.domain_id = domains.value[0].id
  if (!alias.value.domain_id && domains.value[0]) alias.value.domain_id = domains.value[0].id
}

function selectTab(key) {
  managedBox.value = null
  tab.value = key
  error.value = ''
  message.value = ''
}

function manageMailbox(item) {
  error.value = ''
  message.value = ''
  managedBox.value = item
}

function onGrantsSaved(id, ids) {
  if (id === session.user.id) ownGrants.value = ids
}

const activeDomainIDs = computed(() => new Set(domains.value.filter((item) => item.active).map((item) => item.id)))
const boxesByEmail = computed(() => new Map(mailboxes.value.map((item) => [item.email, item])))

function canOpen(item) {
  return item.active && activeDomainIDs.value.has(item.domain_id) && (item.id === session.user.id || ownGrants.value.includes(item.id))
}

function canSendAs(item) {
  const target = item.destinations.length === 1 && boxesByEmail.value.get(item.destinations[0])
  return item.source !== '*' && target?.active && activeDomainIDs.value.has(target.domain_id)
    && activeDomainIDs.value.has(item.domain_id) && !boxesByEmail.value.has(item.source + '@' + item.domain)
}

async function toggleAliasSending(item) {
  if (updatingAlias.value) return
  updatingAlias.value = true
  error.value = ''
  message.value = ''
  const enabled = !item.send_as
  try {
    await api('/api/admin/aliases/' + item.id, { method: 'PATCH', body: { send_as: enabled } })
    item.send_as = enabled
    message.value = (enabled ? '已开启发件授权 ' : '已关闭发件授权 ') + item.source + '@' + item.domain
  } catch (err) {
    error.value = err.message
  } finally {
    updatingAlias.value = false
  }
}

function aliasAdded(item) {
  aliases.value.push(item)
  error.value = ''
  message.value = '已绑定发件别名 ' + item.source + '@' + item.domain
}

async function addDomain() {
  message.value = ''
  try {
    await api('/api/admin/domains', { method: 'POST', body: { name: domainName.value } })
    domainName.value = ''
    message.value = '域名已添加'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function toggleDomain(item) {
  await api('/api/admin/domains/' + item.id, { method: 'PATCH', body: { active: !item.active } })
  await load()
}

async function removeDomain(item) {
  if (!window.confirm('删除域名 ' + item.name + ' ？')) return
  try {
    await api('/api/admin/domains/' + item.id, { method: 'DELETE' })
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function showDns(item) {
  dns.value = await api('/api/admin/dns?domain=' + encodeURIComponent(item.name))
  tab.value = 'domains'
}

async function addMailbox() {
  error.value = ''
  try {
    await api('/api/admin/mailboxes', {
      method: 'POST',
      body: {
        domain_id: Number(box.value.domain_id),
        local_part: box.value.local_part,
        display_name: box.value.display_name,
        password: box.value.password,
        is_admin: false,
        quota_mb: Number(box.value.quota_mb),
      },
    })
    box.value.local_part = ''
    box.value.display_name = ''
    box.value.password = ''
    message.value = '邮箱已创建'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function addAdmin() {
  error.value = ''
  try {
    await api('/api/admin/mailboxes', {
      method: 'POST',
      body: {
        domain_id: Number(adminForm.value.domain_id),
        local_part: adminForm.value.local_part,
        display_name: adminForm.value.display_name,
        password: adminForm.value.password,
        is_admin: true,
        quota_mb: 1024,
      },
    })
    adminForm.value.local_part = ''
    adminForm.value.display_name = ''
    adminForm.value.password = ''
    message.value = '管理员账号已创建'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function setAdmin(item, isAdmin) {
  if (!isAdmin && !window.confirm('取消 ' + item.email + ' 的管理员权限？该账号仍可登录自己的邮箱。')) return
  error.value = ''
  try {
    await api('/api/admin/mailboxes/' + item.id, { method: 'PATCH', body: { is_admin: isAdmin } })
    message.value = isAdmin ? '已授予管理员' : '已取消管理员'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

function signOut() {
  logout()
  router.push('/admin/login')
}

async function toggleBox(item) {
  await api('/api/admin/mailboxes/' + item.id, { method: 'PATCH', body: { active: !item.active } })
  await load()
}

async function removeBox(item) {
  if (!window.confirm('删除邮箱 ' + item.email + ' 及其全部邮件？')) return
  try {
    await api('/api/admin/mailboxes/' + item.id, { method: 'DELETE' })
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function editBox(item) {
  const name = window.prompt('显示名', item.display_name || '')
  if (name === null) return
  const current = item.quota_bytes ? String(Math.round(item.quota_bytes / 1048576)) : '0'
  const quota = window.prompt('容量 MB，0 为不限制', current)
  if (quota === null) return
  try {
    await api('/api/admin/mailboxes/' + item.id, {
      method: 'PATCH',
      body: { display_name: name, quota_mb: Number(quota) },
    })
    message.value = '邮箱已更新'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function resetPassword(item) {
  const password = window.prompt('为 ' + item.email + ' 设置新密码（至少 8 位）')
  if (!password) return
  try {
    await api('/api/admin/mailboxes/' + item.id, { method: 'PATCH', body: { password } })
    message.value = '密码已重置'
  } catch (err) {
    error.value = err.message
  }
}

async function addAlias() {
  error.value = ''
  try {
    await api('/api/admin/aliases', {
      method: 'POST',
      body: {
        domain_id: Number(alias.value.domain_id),
        source: alias.value.source,
        destinations: alias.value.destinations.split(/[,;\s]+/).filter(Boolean),
      },
    })
    alias.value.source = ''
    alias.value.destinations = ''
    message.value = '别名已添加'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function removeAlias(item) {
  await api('/api/admin/aliases/' + item.id, { method: 'DELETE' })
  await load()
}

const queueStatus = { pending: '等待', sending: '发送中', sent: '已送出', failed: '失败' }

async function retry(item) {
  await api('/api/admin/queue/' + item.id + '/retry', { method: 'POST' })
  message.value = '已重新排队'
  await load()
}

async function removeQueue(item) {
  if (!window.confirm('从队列里去掉这封信？')) return
  try {
    await api('/api/admin/queue/' + item.id, { method: 'DELETE' })
    message.value = '已从队列移除'
    await load()
  } catch (err) {
    error.value = err.message
  }
}

async function copy(text) {
  await navigator.clipboard.writeText(text)
  message.value = '已复制'
}

function quotaLabel(item) {
  if (!item.quota_bytes) return '不限制'
  return fmtSize(item.quota_bytes)
}

onMounted(async () => {
  try {
    await load()
  } catch (err) {
    error.value = err.message
  }
})
</script>

<template>
  <div class="console">
    <aside class="console-side">
      <div class="brand">
        <div class="logo">M</div>
        <div>
          <strong>Mailshow</strong>
          <span>管理控制台</span>
        </div>
      </div>
      <nav class="console-nav">
        <button v-for="item in nav" :key="item[0]" type="button" :class="{ active: tab === item[0] }" @click="selectTab(item[0])">{{ item[1] }}</button>
      </nav>
      <div class="side-foot">
        <div class="who">{{ session.user?.email }}</div>
        <RouterLink to="/mail">返回邮箱</RouterLink>
        <button type="button" @click="signOut">退出控制台</button>
      </div>
    </aside>
    <main class="console-main">
    <h1>{{ nav.find((item) => item[0] === tab)?.[1] }}</h1>
    <p class="ok">{{ message }}</p>
    <p class="error">{{ error }}</p>

    <section v-if="tab === 'overview' && overview" class="stats">
      <div class="stat"><span>域名</span><b>{{ overview.stats.domains }}</b></div>
      <div class="stat"><span>邮箱</span><b>{{ overview.stats.mailboxes }}</b></div>
      <div class="stat"><span>信件</span><b>{{ overview.stats.messages }}</b></div>
      <div class="stat"><span>待发送 / 失败</span><b>{{ overview.stats.queue_pending }} / {{ overview.stats.queue_failed }}</b></div>
    </section>
    <section v-if="tab === 'overview' && overview" class="panel">
      <p>邮件主机名：<strong>{{ overview.hostname }}</strong></p>
      <p>收信监听：{{ overview.smtp_listen }}，提交监听：{{ overview.submission_listen }}</p>
      <p>外发中继：{{ overview.relay ? overview.relay_host : '未配置，将直接查询对方 MX' }}</p>
      <p>DKIM：{{ overview.dkim_domains.length ? overview.dkim_domains.join('、') : '还没有配置签名密钥' }}</p>
      <p>外发限额：{{ overview.outbound_per_hour ? '每个邮箱每小时 ' + overview.outbound_per_hour + ' 个外域收件人' : '不限制' }}</p>
      <p>别名转到外域：{{ overview.external_forward ? '允许' : '已在配置里关闭' }}</p>
    </section>

    <section v-if="tab === 'domains'">
      <form class="panel row" @submit.prevent="addDomain">
        <input v-model="domainName" placeholder="example.com" required />
        <button class="btn" type="submit">添加域名</button>
      </form>
      <div class="table-wrap"><table>
        <thead><tr><th>域名</th><th>状态</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in domains" :key="item.id">
            <td>{{ item.name }}</td>
            <td>{{ item.active ? '启用' : '停用' }}</td>
            <td class="row">
              <button class="btn-ghost" type="button" @click="showDns(item)">解析记录</button>
              <button class="btn-ghost" type="button" @click="toggleDomain(item)">{{ item.active ? '停用' : '启用' }}</button>
              <button class="btn-danger" type="button" @click="removeDomain(item)">删除</button>
            </td>
          </tr>
        </tbody>
      </table></div>
      <section v-if="dns" class="panel" style="margin-top: 14px">
        <h2>{{ dns.domain }} 的 DNS</h2>
        <p v-for="note in dns.notes" :key="note" class="muted">{{ note }}</p>
        <table>
          <thead><tr><th>类型</th><th>主机名</th><th>值</th><th></th></tr></thead>
          <tbody>
            <tr v-for="(record, index) in dns.records" :key="index">
              <td>{{ record.type }}</td>
              <td class="dns">{{ record.host }}</td>
              <td class="dns">{{ record.value }}</td>
              <td><button class="btn-ghost" type="button" @click="copy(record.host + ' ' + record.type + ' ' + record.value)">复制</button></td>
            </tr>
          </tbody>
        </table>
      </section>
    </section>

    <MailboxAccessPanel v-if="tab === 'boxes' && managedBox" :key="managedBox.id" :account="managedBox"
      :mailboxes="mailboxes" :domains="domains" :aliases="aliases" :can-send-as="canSendAs" :updating-alias="updatingAlias"
      @back="selectTab('boxes')" @grants-saved="onGrantsSaved" @toggle-alias="toggleAliasSending" @alias-added="aliasAdded" />
    <section v-else-if="tab === 'boxes'">
      <form class="panel" @submit.prevent="addMailbox">
        <div class="form-grid">
          <select v-model="box.domain_id" required>
            <option v-for="item in domains" :key="item.id" :value="item.id">{{ item.name }}</option>
          </select>
          <input v-model="box.local_part" placeholder="本地部分，例如 info" required />
          <input v-model="box.display_name" placeholder="显示名" />
          <input v-model="box.password" type="password" placeholder="初始密码" required />
          <input v-model="box.quota_mb" type="number" min="0" placeholder="容量 MB，0 为不限制" />
        </div>
        <button class="btn" type="submit">创建邮箱</button>
        <p class="muted">这里创建的是普通邮箱。管理员请到「管理员」里单独开设。</p>
      </form>
      <div class="table-wrap"><table>
        <thead><tr><th>邮箱</th><th>身份</th><th>容量</th><th>状态</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in mailboxes" :key="item.id">
            <td>{{ item.email }}<div class="muted">{{ item.display_name }}</div></td>
            <td><span class="tag" :class="{ admin: item.is_admin }">{{ item.is_admin ? '管理员' : '用户' }}</span></td>
            <td>{{ quotaLabel(item) }}</td>
            <td>{{ item.active ? '启用' : '停用' }}</td>
            <td class="row">
              <RouterLink v-if="canOpen(item)" class="btn-ghost" :to="{ path: '/mail', query: { mailbox: item.id } }">打开邮箱</RouterLink>
              <button class="btn-ghost" type="button" @click="manageMailbox(item)">授权与发件别名</button>
              <button v-if="!item.is_admin" class="btn-ghost" type="button" @click="setAdmin(item, true)">设为管理员</button>
              <button class="btn-ghost" type="button" @click="editBox(item)">修改</button>
              <button class="btn-ghost" type="button" @click="resetPassword(item)">重置密码</button>
              <button class="btn-ghost" type="button" @click="toggleBox(item)">{{ item.active ? '停用' : '启用' }}</button>
              <button class="btn-danger" type="button" @click="removeBox(item)">删除</button>
            </td>
          </tr>
        </tbody>
      </table></div>
    </section>

    <section v-if="tab === 'admins'">
      <form class="panel" @submit.prevent="addAdmin">
        <h2>新建管理员</h2>
        <p class="muted">管理员可以登录控制台，也可以使用自己的邮箱。取消权限后，邮箱登录仍然有效。系统会保留至少一个启用中的管理员。</p>
        <div class="form-grid">
          <select v-model="adminForm.domain_id" required>
            <option v-for="item in domains" :key="item.id" :value="item.id">{{ item.name }}</option>
          </select>
          <input v-model="adminForm.local_part" placeholder="本地部分，例如 ops" required />
          <input v-model="adminForm.display_name" placeholder="显示名" />
          <input v-model="adminForm.password" type="password" placeholder="初始密码，至少 8 位" required />
        </div>
        <button class="btn" type="submit">创建管理员</button>
      </form>
      <div class="table-wrap"><table>
        <thead><tr><th>管理员</th><th>状态</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in admins" :key="item.id">
            <td>{{ item.email }}<div class="muted">{{ item.display_name }}</div></td>
            <td><span class="tag" :class="{ on: item.active }">{{ item.active ? '启用' : '停用' }}</span></td>
            <td class="row">
              <button class="btn-ghost" type="button" @click="resetPassword(item)">重置密码</button>
              <button class="btn-ghost" type="button" @click="toggleBox(item)">{{ item.active ? '停用' : '启用' }}</button>
              <button class="btn-danger" type="button" @click="setAdmin(item, false)">取消管理员</button>
            </td>
          </tr>
        </tbody>
      </table></div>
    </section>

    <section v-if="tab === 'aliases'">
      <form class="panel" @submit.prevent="addAlias">
        <div class="form-grid">
          <select v-model="alias.domain_id">
            <option v-for="item in domains" :key="item.id" :value="item.id">{{ item.name }}</option>
          </select>
          <input v-model="alias.source" placeholder="info 或 * 代表全收" required />
          <input v-model="alias.destinations" placeholder="转发到，多个用逗号" required />
        </div>
        <button class="btn" type="submit">添加别名</button>
        <p class="muted">转发到外域会从这台服务器再发出去，垃圾邮件投诉会记在本机 IP 上。个人域名不建议这么做。</p>
      </form>
      <div class="table-wrap"><table>
        <thead><tr><th>别名</th><th>转发到</th><th>发件授权</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in aliases" :key="item.id">
            <td>{{ item.source === '*' ? '*@' + item.domain : item.source + '@' + item.domain }}</td>
            <td>{{ item.destinations.join(', ') }}</td>
            <td>
              <button v-if="item.send_as || canSendAs(item)" class="btn-ghost" type="button" :disabled="updatingAlias" @click="toggleAliasSending(item)">
                {{ item.send_as ? '关闭发件' : '开启发件' }}
              </button>
              <span v-else class="muted">仅转发</span>
            </td>
            <td><button class="btn-danger" type="button" @click="removeAlias(item)">删除</button></td>
          </tr>
        </tbody>
      </table></div>
    </section>

    <section v-if="tab === 'queue'">
      <div class="table-wrap"><table>
        <thead><tr><th>时间</th><th>从</th><th>到</th><th>状态</th><th>错误</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in queue" :key="item.id">
            <td>{{ fmtFull(item.created_at) }}</td>
            <td>{{ item.mail_from }}</td>
            <td>{{ item.rcpt_to }}</td>
            <td>{{ queueStatus[item.status] || item.status }} · {{ item.attempts }} 次</td>
            <td class="muted">{{ item.last_error }}<div v-if="item.status === 'pending'">下次 {{ fmtFull(item.next_try) }}</div></td>
            <td class="row">
              <button v-if="item.status === 'failed' || item.status === 'pending'" class="btn-ghost" type="button" @click="retry(item)">重试</button>
              <button v-if="item.status === 'failed' || item.status === 'pending'" class="btn-danger" type="button" @click="removeQueue(item)">移除</button>
            </td>
          </tr>
        </tbody>
      </table></div>
      <p v-if="!queue.length" class="empty">队列是空的。</p>
    </section>
    </main>
  </div>
</template>
