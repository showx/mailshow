import { createRouter, createWebHistory } from 'vue-router'
import { getToken } from './api'
import { refreshMe, session } from './session'
import LoginView from './views/LoginView.vue'
import MailView from './views/MailView.vue'
import AdminView from './views/AdminView.vue'
import SettingsView from './views/SettingsView.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', redirect: '/mail' },
    { path: '/login', component: LoginView, meta: { public: true } },
    { path: '/mail', component: MailView },
    { path: '/admin', component: AdminView, meta: { admin: true } },
    { path: '/settings', component: SettingsView },
  ],
})

router.beforeEach(async (to) => {
  if (to.meta.public) {
    if (getToken() && to.path === '/login') return '/mail'
    return true
  }
  if (!getToken()) return '/login'
  if (!session.user) {
    try {
      await refreshMe()
    } catch {
      return '/login'
    }
  }
  if (to.meta.admin && !session.user?.is_admin) return '/mail'
  return true
})

export default router
