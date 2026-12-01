<script setup>
import { computed, onMounted, ref } from 'vue'
import { api } from '../api'

const props = defineProps({
  account: { type: Object, required: true },
  mailboxes: { type: Array, required: true },
  domains: { type: Array, required: true },
  aliases: { type: Array, required: true },
  canSendAs: { type: Function, required: true },
  updatingAlias: Boolean,
})
const emit = defineEmits(['back', 'grants-saved', 'alias-added', 'toggle-alias'])
const selected = ref([])
const original = ref([])
const loaded = ref(false)
const saving = ref(false)
const grantError = ref('')
const grantMessage = ref('')
const aliasError = ref('')
const adding = ref(false)
const activeDomains = computed(() => props.domains.filter((item) => item.active))
const domainID = ref(activeDomains.value.find((item) => item.id === props.account.domain_id)?.id || activeDomains.value[0]?.id)
const localPart = ref('')
const otherBoxes = computed(() => props.mailboxes.filter((item) => item.id !== props.account.id))
const changed = computed(() => original.value.length !== selected.value.length || original.value.some((id) => !selected.value.includes(id)))
const accountAliases = computed(() => props.aliases.filter((item) =>
  item.source !== '*' && item.destinations.length === 1 && item.destinations[0] === props.account.email))
const accountActive = computed(() => props.account.active && activeDomains.value.some((item) => item.id === props.account.domain_id))
const url = '/api/admin/mailboxes/' + props.account.id + '/access'

async function loadGrants() {
  grantError.value = ''
  try {
    const { mailbox_ids } = await api(url)
    original.value = mailbox_ids
    selected.value = [...mailbox_ids]
    loaded.value = true
  } catch (err) {
    grantError.value = err.message
  }
}

async function saveGrants() {
  if (!loaded.value || saving.value) return
  saving.value = true
  grantError.value = ''
  grantMessage.value = ''
  const ids = [...selected.value]
  try {
    await api(url, { method: 'PUT', body: { mailbox_ids: ids } })
    original.value = ids
    grantMessage.value = '邮箱授权已保存'
    emit('grants-saved', props.account.id, ids)
  } catch (err) {
    grantError.value = err.message
  } finally {
    saving.value = false
  }
}

function boxEnabled(item) {
  return item.active && activeDomains.value.some((domain) => domain.id === item.domain_id)
}

async function addAlias() {
  if (adding.value) return
  aliasError.value = ''
  adding.value = true
  try {
    const item = await api('/api/admin/aliases', {
      method: 'POST',
      body: { domain_id: domainID.value, source: localPart.value.trim(), destinations: [props.account.email], send_as: true },
    })
    emit('alias-added', item)
    localPart.value = ''
  } catch (err) {
    aliasError.value = err.message
  } finally {
    adding.value = false
  }
}

onMounted(loadGrants)
</script>

<template>
  <button class="btn-ghost" type="button" @click="emit('back')">返回邮箱列表</button>
  <h2 class="account-address">{{ account.email }}</h2>
  <form class="panel" @submit.prevent="saveGrants">
    <h2>此账号可管理的邮箱</h2>
    <p class="muted">登录后可切换到勾选的邮箱，查看、发送和整理邮件。账号自己的邮箱始终可用。</p>
    <p v-if="grantError" class="error" role="alert">{{ grantError }}</p>
    <template v-if="loaded">
      <div v-if="otherBoxes.length" class="grant-choices">
        <label v-for="item in otherBoxes" :key="item.id">
          <input v-model="selected" type="checkbox" :value="item.id" :disabled="saving" @change="grantMessage = ''" />
          <span>{{ item.email }}<small v-if="!boxEnabled(item)">（停用中，启用后生效）</small></span>
        </label>
      </div>
      <p v-else class="muted">暂无其他邮箱可授权。</p>
      <button class="btn" type="submit" :disabled="saving || !changed">{{ saving ? '正在保存…' : '保存邮箱授权' }}</button>
      <span v-if="grantMessage" class="ok" role="status">{{ grantMessage }}</span>
    </template>
    <button v-else-if="grantError" class="btn-ghost" type="button" @click="loadGrants">重新加载</button>
    <p v-else class="muted">正在读取授权…</p>
  </form>

  <section class="panel">
    <h2>此邮箱的发件别名</h2>
    <p class="muted">发往别名的来信会转入此邮箱。开启发件后，写信时可以选择该别名作为发件人。</p>
    <ul v-if="accountAliases.length" class="bound-aliases">
      <li v-for="item in accountAliases" :key="item.id" class="row">
        <strong>{{ item.source }}@{{ item.domain }}</strong>
        <span class="muted">{{ item.send_as ? (canSendAs(item) ? '可发件' : '暂不可发件') : '仅转发' }}</span>
        <button v-if="item.send_as || canSendAs(item)" class="btn-ghost" type="button" :disabled="updatingAlias" @click="emit('toggle-alias', item)">
          {{ item.send_as ? '关闭发件' : '开启发件' }}
        </button>
      </li>
    </ul>
    <p v-else class="muted">尚未绑定别名。</p>
    <form v-if="accountActive" @submit.prevent="addAlias">
      <div class="form-grid">
        <label>别名地址的本地部分<input v-model="localPart" placeholder="例如 support" required maxlength="64" /></label>
        <label>别名域名<select v-model="domainID" required>
          <option v-for="item in activeDomains" :key="item.id" :value="item.id">{{ item.name }}</option>
        </select></label>
      </div>
      <button class="btn" type="submit" :disabled="adding">{{ adding ? '正在绑定…' : '绑定发件别名' }}</button>
    </form>
    <p v-else class="muted">启用邮箱和所属域名后可绑定发件别名。</p>
    <p v-if="aliasError" class="error" role="alert">{{ aliasError }}</p>
  </section>
</template>

<style scoped>
.account-address { font-size: 18px; overflow-wrap: anywhere; }
.grant-choices { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 240px), 1fr)); max-height: 18rem; overflow: auto; margin-bottom: 12px; }
.grant-choices label { display: flex; align-items: center; gap: 8px; margin: 0; padding: 6px 2px; overflow-wrap: anywhere; }
.grant-choices input { flex: none; }
.bound-aliases { padding: 0; list-style: none; }
.bound-aliases li { padding: 6px 0; overflow-wrap: anywhere; }
.form-grid label { margin: 0; }
.form-grid label input, .form-grid label select { margin-top: 4px; }
</style>
