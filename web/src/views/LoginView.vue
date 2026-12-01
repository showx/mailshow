<script setup>
import { ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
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
  <div class="gate">
    <section class="gate-brand">
      <div>
        <div class="logo">M</div>
        <h1>自己的域名，自己的邮局。</h1>
        <p>Mailshow 跑在你的服务器上。收信、发信、账号和队列都留在本机，不经过别人的邮箱服务。</p>
        <div class="gate-points">
          <span>网页收发，支持附件、草稿和分拣</span>
          <span>SPF 与 DKIM 核对后写入每封信</span>
          <span>管理控制台与邮箱登录分开</span>
        </div>
      </div>
      <p>收信端口 25 · 提交端口 587</p>
    </section>
    <section class="gate-panel">
      <form class="card" @submit.prevent="submit">
        <p class="eyebrow">邮箱</p>
        <h2>登录</h2>
        <p class="muted">使用分配给你的邮箱账号。</p>
        <label for="email">邮箱</label>
        <input id="email" v-model="email" autocomplete="username" required />
        <label for="password">密码</label>
        <input id="password" v-model="password" type="password" autocomplete="current-password" required />
        <p class="error">{{ error }}</p>
        <button class="btn" type="submit" :disabled="pending">{{ pending ? '正在登录…' : '进入邮箱' }}</button>
        <p class="fine">管理员请使用 <RouterLink to="/admin/login">控制台登录</RouterLink>。普通邮箱不能进入后台。</p>
      </form>
    </section>
  </div>
</template>
