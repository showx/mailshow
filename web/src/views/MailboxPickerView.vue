<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { api } from '../api'
import MailView from './MailView.vue'

const route = useRoute()
const mailboxes = ref([])
const loaded = ref(false)
const error = ref('')
let request = 0
const mailbox = computed(() => {
  if (route.query.mailbox == null) return mailboxes.value[0]
  return mailboxes.value.find(item => String(item.id) === route.query.mailbox)
})

async function refresh() {
  const current = ++request
  try {
    const data = await api('/api/mailboxes')
    if (current !== request) return
    mailboxes.value = data.items
    error.value = ''
  } catch (err) {
    if (current === request) error.value = err.message
  } finally {
    if (current === request) loaded.value = true
  }
}

onMounted(() => {
  refresh()
  window.addEventListener('focus', refresh)
})
onUnmounted(() => {
  request++
  window.removeEventListener('focus', refresh)
})
</script>

<template>
  <MailView v-if="mailbox" :key="mailbox.id" :mailbox="mailbox" :mailboxes="mailboxes" @refresh-access="refresh" />
  <main v-else class="page">
    <h1>邮箱</h1>
    <p v-if="!loaded" role="status">正在加载可用邮箱…</p>
    <template v-else>
      <p class="error" role="alert">{{ error || '当前账号无法访问所选邮箱。' }}</p>
      <button v-if="error" class="btn-ghost" type="button" @click="refresh">重试</button>
      <nav v-if="mailboxes.length" aria-label="可用邮箱" class="row">
        <RouterLink v-for="item in mailboxes" :key="item.id" :to="{ path: '/mail', query: { mailbox: item.id } }">{{ item.email }}</RouterLink>
      </nav>
    </template>
  </main>
</template>
