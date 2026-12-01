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

export function replySender(primary, senders, message) {
  const available = new Map(senders.map(email => [email.toLowerCase(), email]))
  for (const address of splitAddresses([message.to_addrs, message.cc_addrs].join(','))) {
    const sender = available.get(address.toLowerCase())
    if (sender && sender !== primary) return sender
  }
  return primary
}

export function replyHeaders(message) {
  const parent = (message.message_id || '').trim()
  const ancestors = (message.references || message.in_reply_to || '').trim()
  return {
    in_reply_to: parent,
    references: [ancestors, parent].filter(Boolean).join(' '),
  }
}

export function quotaText(used, quota) {
  if (!quota) return fmtSize(used) + ' / 不限制'
  return fmtSize(used) + ' / ' + fmtSize(quota)
}
