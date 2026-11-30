export function fmtTime(value) {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  const now = new Date()
  if (date.toDateString() === now.toDateString()) {
    return date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })
  }
  return date.toLocaleDateString('zh-CN', { month: 'numeric', day: 'numeric' })
}

export function fmtFull(value) {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return date.toLocaleString('zh-CN', { hour12: false })
}

export function fmtSize(n) {
  const size = Number(n) || 0
  if (size < 1024) return size + ' B'
  if (size < 1024 * 1024) return (size / 1024).toFixed(1) + ' KB'
  return (size / 1024 / 1024).toFixed(1) + ' MB'
}

export function splitAddresses(value) {
  return String(value || '')
    .split(/[,;，；\s]+/)
    .map((item) => item.trim())
    .filter(Boolean)
}

export function quotaText(used, quota) {
  if (!quota) return fmtSize(used) + ' / 不限制'
  return fmtSize(used) + ' / ' + fmtSize(quota)
}
