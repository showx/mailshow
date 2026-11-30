import { reactive } from 'vue'
import { api, getToken, setToken } from './api'

export const session = reactive({
  user: null,
})

export async function refreshMe() {
  if (!getToken()) {
    session.user = null
    return null
  }
  session.user = await api('/api/me')
  return session.user
}

export function logout() {
  setToken('')
  session.user = null
}
