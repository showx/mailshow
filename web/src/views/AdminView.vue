<script setup>
import { onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { api } from '../api'
import { fmtFull, fmtSize } from '../format'

const tab = ref('overview')
const overview = ref(null)
const domains = ref([])
const mailboxes = ref([])
const aliases = ref([])
const queue = ref([])
const dns = ref(null)
const error = ref('')
const message = ref('')
const domainName = ref('')
const box = ref({ domain_id: '', local_part: '', display_name: '', password: '', is_admin: false, quota_mb: 1024 })
const alias = ref({ domain_id: '', source: '', destinations: '' })

async function load() {
  error.value = ''
  const [ov, domainData, boxData, aliasData, queueData] = await Promise.all([
    api('/api/admin/overview'),
    api('/api/admin/domains'),
    api('/api/admin/mailboxes'),
    api('/api/admin/aliases'),
    api('/api/admin/queue'),
  ])
  overview.value = ov
  domains.value = domainData.items
  mailboxes.value = boxData.items
  aliases.value = aliasData.items
  queue.value = queueData.items
  if (!box.value.domain_id && domains.value[0]) box.value.domain_id = domains.value[0].id
  if (!alias.value.domain_id && domains.value[0]) alias.value.domain_id = domains.value[0].id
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
        is_admin: box.value.is_admin,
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

async function retry(item) {
  await api('/api/admin/queue/' + item.id + '/retry', { method: 'POST' })
  message.value = '已重新排队'
  await load()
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
  <main class="page">
    <div class="topnav">
      <div>
        <RouterLink to="/mail">← 返回信件</RouterLink>
        <h1 style="font-family: var(--serif); font-weight: 500; margin-bottom: 0">邮局管理</h1>
      </div>
    </div>
    <div class="tabs">
      <button type="button" :class="{ active: tab === 'overview' }" @click="tab = 'overview'">概览</button>
      <button type="button" :class="{ active: tab === 'domains' }" @click="tab = 'domains'">域名</button>
      <button type="button" :class="{ active: tab === 'boxes' }" @click="tab = 'boxes'">邮箱</button>
      <button type="button" :class="{ active: tab === 'aliases' }" @click="tab = 'aliases'">别名</button>
      <button type="button" :class="{ active: tab === 'queue' }" @click="tab = 'queue'">发送队列</button>
    </div>
    <p class="ok">{{ message }}</p>
    <p class="error">{{ error }}</p>

    <section v-if="tab === 'overview' && overview" class="grid">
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
    </section>

    <section v-if="tab === 'domains'">
      <form class="panel row" @submit.prevent="addDomain">
        <input v-model="domainName" placeholder="example.com" required />
        <button class="btn" type="submit">添加域名</button>
      </form>
      <table>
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
      </table>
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

    <section v-if="tab === 'boxes'">
      <form class="panel" @submit.prevent="addMailbox">
        <div class="form-grid">
          <select v-model="box.domain_id" required>
            <option v-for="item in domains" :key="item.id" :value="item.id">{{ item.name }}</option>
          </select>
          <input v-model="box.local_part" placeholder="本地部分，例如 info" required />
          <input v-model="box.display_name" placeholder="显示名" />
          <input v-model="box.password" type="password" placeholder="初始密码" required />
          <input v-model="box.quota_mb" type="number" min="0" placeholder="容量 MB，0 为不限制" />
          <label class="row"><input v-model="box.is_admin" type="checkbox" style="width: auto" /> 管理员</label>
        </div>
        <button class="btn" type="submit">创建邮箱</button>
      </form>
      <table>
        <thead><tr><th>邮箱</th><th>身份</th><th>容量</th><th>状态</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in mailboxes" :key="item.id">
            <td>{{ item.email }}<div class="muted">{{ item.display_name }}</div></td>
            <td>{{ item.is_admin ? '管理员' : '用户' }}</td>
            <td>{{ quotaLabel(item) }}</td>
            <td>{{ item.active ? '启用' : '停用' }}</td>
            <td class="row">
              <button class="btn-ghost" type="button" @click="resetPassword(item)">重置密码</button>
              <button class="btn-ghost" type="button" @click="toggleBox(item)">{{ item.active ? '停用' : '启用' }}</button>
              <button class="btn-danger" type="button" @click="removeBox(item)">删除</button>
            </td>
          </tr>
        </tbody>
      </table>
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
      </form>
      <table>
        <thead><tr><th>别名</th><th>转发到</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in aliases" :key="item.id">
            <td>{{ item.source === '*' ? '*@' + item.domain : item.source + '@' + item.domain }}</td>
            <td>{{ item.destinations.join(', ') }}</td>
            <td><button class="btn-danger" type="button" @click="removeAlias(item)">删除</button></td>
          </tr>
        </tbody>
      </table>
    </section>

    <section v-if="tab === 'queue'">
      <table>
        <thead><tr><th>时间</th><th>从</th><th>到</th><th>状态</th><th>错误</th><th></th></tr></thead>
        <tbody>
          <tr v-for="item in queue" :key="item.id">
            <td>{{ fmtFull(item.created_at) }}</td>
            <td>{{ item.mail_from }}</td>
            <td>{{ item.rcpt_to }}</td>
            <td>{{ item.status }} · {{ item.attempts }}</td>
            <td class="muted">{{ item.last_error }}</td>
            <td><button v-if="item.status === 'failed' || item.status === 'pending'" class="btn-ghost" type="button" @click="retry(item)">重试</button></td>
          </tr>
        </tbody>
      </table>
      <p v-if="!queue.length" class="empty">队列是空的。</p>
    </section>
  </main>
</template>
