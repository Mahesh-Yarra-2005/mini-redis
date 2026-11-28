export const ALLOWED_COMMANDS = [
  'PING',
  'GET',
  'SET',
  'DEL',
  'EXPIRE',
  'PEXPIRE',
  'TTL',
  'PTTL',
  'PERSIST',
  'INFO',
  'STATS',
]

const ALLOWED_SET = new Set(ALLOWED_COMMANDS)
const MAX_ARGS = 6
const MAX_ARG_BYTES = 1024
const encoder = new TextEncoder()

/**
 * Splits a command string into arguments, preserving empty quoted strings
 * and supporting backslash escapes inside quotes.
 */
export function tokenizeCommand(input) {
  const args = []
  let current = ''
  let quote = null
  let inToken = false

  for (let i = 0; i < input.length; i++) {
    const ch = input[i]

    if (quote) {
      if (ch === '\\' && i + 1 < input.length) {
        const next = input[i + 1]
        if (next === 'n') {
          current += '\n'
        } else if (next === 'r') {
          current += '\r'
        } else if (next === 't') {
          current += '\t'
        } else {
          current += next
        }
        i++
      } else if (ch === quote) {
        quote = null
      } else {
        current += ch
      }
      continue
    }

    if (ch === '"' || ch === "'") {
      quote = ch
      inToken = true
    } else if (/\s/.test(ch)) {
      if (inToken) {
        args.push(current)
        current = ''
        inToken = false
      }
    } else {
      current += ch
      inToken = true
    }
  }

  if (quote !== null) {
    return { error: 'Unclosed quote' }
  }

  if (inToken) {
    args.push(current)
  }

  return { args }
}

/**
 * Validates command allowlist, argument count, and UTF-8 byte length limits
 * matching the gateway backend contract.
 */
export function validateCommand(args) {
  if (!args || args.length === 0) {
    return { error: 'Empty command' }
  }

  const cmd = args[0].toUpperCase()
  if (!ALLOWED_SET.has(cmd)) {
    return {
      error: `Command ${cmd} is not allowed in this playground. Allowed: ${ALLOWED_COMMANDS.join(', ')}`,
    }
  }

  if (args.length > MAX_ARGS) {
    return { error: `Too many arguments (max ${MAX_ARGS}).` }
  }

  for (let i = 0; i < args.length; i++) {
    const byteLen = encoder.encode(args[i]).length
    if (byteLen > MAX_ARG_BYTES) {
      return {
        error: `Argument ${i + 1} exceeds ${MAX_ARG_BYTES} bytes (${byteLen} bytes).`,
      }
    }
  }

  return { valid: true }
}
