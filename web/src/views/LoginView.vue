<script setup>
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { api, setToken } from '../api'
import { session } from '../session'

const router = useRouter()
const email = ref('')
const password = ref('')
const error = ref('')
const pending = ref(false)

async function submit() {
  error.value = ''
  pending.value = true
  try {
    const data = await api('/api/login', {
      method: 'POST',
      body: { email: email.value, password: password.value },
    })
    setToken(data.token)
    session.user = data.user
    router.push('/mail')
  } catch (err) {
    error.value = err.message
  } finally {
    pending.value = false
  }
}
</script>

<template>
  <div class="login-page">
    <section class="login-hero">
      <div>
        <div class="mark">邮</div>
        <h1>把自己的域名，收成一封信。</h1>
        <p>Mailshow 跑在你的 Linux 服务器上。它接收发往你域名的邮件，也从网页把信送出去。账号、信件和队列都先放在本机 SQLite 里。</p>
      </div>
      <p>收信端口 25 · 提交端口 587 · 网页邮局</p>
    </section>
    <section class="login-panel">
      <form class="card" @submit.prevent="submit">
        <h2>登录邮箱</h2>
        <p class="muted">使用管理员或普通邮箱账号。</p>
        <label for="email">邮箱</label>
        <input id="email" v-model="email" autocomplete="username" required />
        <label for="password">密码</label>
        <input id="password" v-model="password" type="password" autocomplete="current-password" required />
        <p class="error">{{ error }}</p>
        <button class="btn" type="submit" :disabled="pending">{{ pending ? '正在登录…' : '进入邮局' }}</button>
      </form>
    </section>
  </div>
</template>
