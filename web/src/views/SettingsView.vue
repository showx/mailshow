<script setup>
import { computed, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { api, setToken } from '../api'
import { quotaText } from '../format'
import { session } from '../session'

const name = ref(session.user?.display_name || '')
const current = ref('')
const next = ref('')
const message = ref('')
const error = ref('')
const blocks = ref([])
const blockAddr = ref('')
const prefs = ref({ signature: '', rules: [] })
const rule = ref({ field: 'from', match: 'contains', value: '', action: 'spam' })
const fieldNames = { from: '发件人', subject: '主题', to: '收件人' }
const matchNames = { contains: '包含', is: '等于' }
const actionNames = { spam: '放进垃圾邮件', trash: '放进废纸篓', inbox: '放进收件箱', star: '加星标', read: '标为已读' }

const ratio = computed(() => {
  const quota = session.user?.quota_bytes || 0
  if (!quota) return 0
  return Math.min(100, Math.round(((session.user?.used_bytes || 0) / quota) * 100))
})

async function saveName() {
  error.value = ''
  message.value = ''
  try {
    session.user = await api('/api/me', { method: 'PATCH', body: { display_name: name.value } })
    message.value = '显示名已更新'
  } catch (err) {
    error.value = err.message
  }
}

async function loadPrefs() {
  const data = await api('/api/preferences')
  prefs.value = { signature: data.signature || '', rules: data.rules || [] }
}

async function savePrefs() {
  error.value = ''
  message.value = ''
  try {
    prefs.value = await api('/api/preferences', { method: 'PUT', body: prefs.value })
    if (!prefs.value.rules) prefs.value.rules = []
    message.value = '签名和分拣规则已保存'
  } catch (err) {
    error.value = err.message
  }
}

function addRule() {
  const value = rule.value.value.trim()
  if (!value) {
    error.value = '请先填写规则内容'
    return
  }
  prefs.value.rules.push({ ...rule.value, value })
  rule.value.value = ''
  error.value = ''
}

function removeRule(index) {
  prefs.value.rules.splice(index, 1)
}

async function loadBlocks() {
  const data = await api('/api/blocks')
  blocks.value = data.items || []
}

async function addBlock() {
  error.value = ''
  message.value = ''
  try {
    await api('/api/blocks', { method: 'POST', body: { address: blockAddr.value } })
    blockAddr.value = ''
    message.value = '已加入拒收名单'
    await loadBlocks()
  } catch (err) {
    error.value = err.message
  }
}

async function removeBlock(address) {
  error.value = ''
  try {
    await api('/api/blocks', { method: 'DELETE', body: { address } })
    message.value = '已取消拒收'
    await loadBlocks()
  } catch (err) {
    error.value = err.message
  }
}

async function savePassword() {
  error.value = ''
  message.value = ''
  try {
    const data = await api('/api/me/password', {
      method: 'POST',
      body: { current: current.value, next: next.value },
    })
    setToken(data.token)
    session.user = data.user
    current.value = ''
    next.value = ''
    message.value = '密码已更新，其他登录会失效'
  } catch (err) {
    error.value = err.message
  }
}

onMounted(() => {
  Promise.all([loadBlocks(), loadPrefs()]).catch((err) => {
    error.value = err.message
  })
})
</script>

<template>
  <main class="page">
    <div class="topnav">
      <RouterLink to="/mail">← 返回信件</RouterLink>
      <RouterLink v-if="session.user?.is_admin" to="/admin">管理控制台</RouterLink>
    </div>
    <h1>邮箱设置</h1>
    <p>{{ session.user?.email }}</p>
    <p class="muted">已用 {{ quotaText(session.user?.used_bytes, session.user?.quota_bytes) }}</p>
    <div class="bar" v-if="session.user?.quota_bytes"><span :style="{ width: ratio + '%' }"></span></div>

    <section class="panel">
      <h2>显示名</h2>
      <label>对方收到信时看到的名字</label>
      <input v-model="name" />
      <div class="row" style="margin-top: 12px">
        <button class="btn" type="button" @click="saveName">保存</button>
      </div>
    </section>
    <section class="panel">
      <h2>修改密码</h2>
      <label>当前密码</label>
      <input v-model="current" type="password" autocomplete="current-password" />
      <label>新密码</label>
      <input v-model="next" type="password" autocomplete="new-password" />
      <div class="row" style="margin-top: 12px">
        <button class="btn" type="button" @click="savePassword">更新密码</button>
      </div>
    </section>
    <section class="panel">
      <h2>签名</h2>
      <p class="muted">新邮件、回复和转发会自动带上这段话。</p>
      <textarea v-model="prefs.signature" style="min-height: 110px" placeholder="张三 · example.com"></textarea>
    </section>
    <section class="panel">
      <h2>分拣规则</h2>
      <p class="muted">按顺序匹配。文件夹动作以第一条命中的为准，星标和已读可以同时生效。收件箱规则可以用来把误判的发件人捞回来。</p>
      <div class="form-grid">
        <select v-model="rule.field">
          <option value="from">发件人</option>
          <option value="subject">主题</option>
          <option value="to">收件人</option>
        </select>
        <select v-model="rule.match">
          <option value="contains">包含</option>
          <option value="is">等于</option>
        </select>
        <input v-model="rule.value" placeholder="例如 boss@example.com" />
        <select v-model="rule.action">
          <option value="spam">放进垃圾邮件</option>
          <option value="trash">放进废纸篓</option>
          <option value="inbox">放进收件箱</option>
          <option value="star">加星标</option>
          <option value="read">标为已读</option>
        </select>
      </div>
      <button class="btn-ghost" type="button" @click="addRule">加入规则</button>
      <div v-for="(item, index) in prefs.rules" :key="index" class="spread" style="margin-top: 8px">
        <span>{{ fieldNames[item.field] }} {{ matchNames[item.match] }}「{{ item.value }}」→ {{ actionNames[item.action] }}</span>
        <button class="btn-ghost" type="button" @click="removeRule(index)">去掉</button>
      </div>
      <div class="row" style="margin-top: 12px">
        <button class="btn" type="button" @click="savePrefs">保存签名和规则</button>
      </div>
    </section>
    <section class="panel">
      <h2>拒收名单</h2>
      <p class="muted">名单里的地址再来信时，会直接放进垃圾邮件。</p>
      <form class="row" @submit.prevent="addBlock">
        <input v-model="blockAddr" placeholder="spam@example.net" />
        <button class="btn" type="submit">添加</button>
      </form>
      <p v-if="!blocks.length" class="muted">还没有拒收的地址。</p>
      <div v-for="address in blocks" :key="address" class="spread" style="margin-top: 8px">
        <span>{{ address }}</span>
        <button class="btn-ghost" type="button" @click="removeBlock(address)">取消</button>
      </div>
    </section>
    <p class="ok">{{ message }}</p>
    <p class="error">{{ error }}</p>
  </main>
</template>
