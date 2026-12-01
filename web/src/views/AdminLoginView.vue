<script setup>
import { ref } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { api, setToken } from '../api'
import { session } from '../session'

const router = useRouter()
const route = useRoute()
const email = ref('')
const password = ref('')
const error = ref(route.query.denied ? '当前账号没有管理权限。控制台只允许管理员进入。' : '')
const pending = ref(false)

async function submit() {
  error.value = ''
  pending.value = true
  try {
    const data = await api('/api/login', {
      method: 'POST',
      body: { email: email.value, password: password.value },
    })
    if (!data.user?.is_admin) {
      error.value = '这个账号不是管理员，不能进入控制台。'
      return
    }
    setToken(data.token)
    session.user = data.user
    router.push('/admin')
  } catch (err) {
    error.value = err.message
  } finally {
    pending.value = false
  }
}
</script>

<template>
  <div class="gate">
    <section class="gate-brand">
      <div>
        <div class="logo">M</div>
        <h1>管理控制台</h1>
        <p>域名、邮箱、管理员、别名和发送队列都在这里。只有被授予管理员的账号可以登录。</p>
        <div class="gate-points">
          <span>与普通邮箱登录分开</span>
          <span>接口同样校验管理员身份</span>
          <span>至少保留一个启用中的管理员</span>
        </div>
      </div>
      <p>未授权的访问会被拒绝。</p>
    </section>
    <section class="gate-panel">
      <form class="card" @submit.prevent="submit">
        <p class="eyebrow">管理员</p>
        <h2>控制台登录</h2>
        <p class="muted">请使用管理员邮箱。普通邮箱会被拒绝。</p>
        <label for="admin-email">管理员邮箱</label>
        <input id="admin-email" v-model="email" autocomplete="username" required />
        <label for="admin-password">密码</label>
        <input id="admin-password" v-model="password" type="password" autocomplete="current-password" required />
        <p class="error">{{ error }}</p>
        <button class="btn" type="submit" :disabled="pending">{{ pending ? '正在核对…' : '进入控制台' }}</button>
        <p class="fine"><RouterLink to="/login">返回邮箱登录</RouterLink></p>
      </form>
    </section>
  </div>
</template>
