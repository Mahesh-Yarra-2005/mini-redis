export function escapeWire(wire) {
  if (!wire) return ''
  return wire.replace(/\r\n/g, '\\r\\n\n').trimEnd()
}

export function formatReplyValue(reply, type) {
  if (type === 'null_bulk' || reply === null) return '(nil)'
  if (type === 'error') return `(error) ${reply}`
  if (type === 'integer') return `(integer) ${reply}`
  if (type === 'bulk_string') return `"${reply}"`
  if (Array.isArray(reply)) {
    if (reply.length === 0) return '(empty array)'
    return reply
      .map((item, idx) => `${idx + 1}) ${typeof item === 'object' ? JSON.stringify(item) : item}`)
      .join('\n')
  }
  if (typeof reply === 'object') {
    return JSON.stringify(reply, null, 2)
  }
  return String(reply)
}
