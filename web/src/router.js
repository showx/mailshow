import { createRouter, createWebHistory } from 'vue-router'
import { getToken } from './api'
import { refreshMe, session } from './session'
import LoginView from './views/LoginView.vue'
import AdminLoginView from './views/AdminLoginView.vue'
import MailboxPickerView from './views/MailboxPickerView.vue'
import AdminView from './views/AdminView.vue'
import SettingsView from './views/SettingsView.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', redirect: '/mail' },
    { path: '/login', component: LoginView, meta: { public: true } },
    { path: '/admin/login', component: AdminLoginView, meta: { public: true } },
    { path: '/mail', component: MailboxPickerView },
    { path: '/admin', component: AdminView, meta: { admin: true } },
    { path: '/settings', component: SettingsView },
  ],
})

router.beforeEach(async (to) => {
  if (to.meta.public) {
    if (!getToken()) return true
    if (!session.user) {
      try {
        await refreshMe()
      } catch {
        return true
      }
    }
    if (to.path === '/login') return '/mail'
    if (to.path === '/admin/login' && session.user?.is_admin) return '/admin'
    return true
  }
  if (!getToken()) return to.meta.admin ? '/admin/login' : '/login'
  if (!session.user) {
    try {
      await refreshMe()
    } catch {
      return to.meta.admin ? '/admin/login' : '/login'
    }
  }
  if (to.meta.admin && !session.user?.is_admin) {
    return { path: '/admin/login', query: { denied: '1' } }
  }
  return true
})

export default router
