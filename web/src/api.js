const TOKEN_KEY = 'mailshow_token'

export function getToken() {
  return sessionStorage.getItem(TOKEN_KEY) || ''
}

export function setToken(token) {
  if (token) sessionStorage.setItem(TOKEN_KEY, token)
  else sessionStorage.removeItem(TOKEN_KEY)
}

export async function api(path, options = {}) {
  const headers = new Headers(options.headers || {})
  const token = getToken()
  if (token) headers.set('Authorization', 'Bearer ' + token)
  let body = options.body
  if (body !== undefined && typeof body !== 'string') {
    headers.set('Content-Type', 'application/json')
    body = JSON.stringify(body)
  }
  const response = await fetch(path, {
    method: options.method || 'GET',
    headers,
    body,
  })
  const text = await response.text()
  let data = {}
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = { error: text }
    }
  }
  if (response.status === 401 && !path.startsWith('/api/login')) {
    setToken('')
    const loginPath = location.pathname.startsWith('/admin') ? '/admin/login' : '/login'
    if (location.pathname !== loginPath) location.assign(loginPath)
    throw new Error(data.error || '登录已失效')
  }
  if (!response.ok) throw new Error(data.error || '请求失败')
  return data
}

export async function downloadFile(path, filename) {
  const response = await fetch(path, {
    headers: { Authorization: 'Bearer ' + getToken() },
  })
  if (!response.ok) throw new Error('下载失败')
  const blob = await response.blob()
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename || 'download'
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(url)
}
