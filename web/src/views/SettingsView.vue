<script setup>
import { computed, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { api, setToken } from '../api'
import { quotaText } from '../format'
import { session } from '../session'

const router = useRouter()
const name = ref(session.user?.display_name || '')
const current = ref('')
const next = ref('')
const message = ref('')
const error = ref('')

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
</script>

<template>
  <main class="page">
    <div class="topnav">
      <RouterLink to="/mail">← 返回信件</RouterLink>
      <button class="btn-ghost" type="button" @click="router.push('/admin')" v-if="session.user?.is_admin">管理后台</button>
    </div>
    <h1 style="font-family: var(--serif); font-weight: 500">邮箱设置</h1>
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
    <p class="ok">{{ message }}</p>
    <p class="error">{{ error }}</p>
  </main>
</template>
