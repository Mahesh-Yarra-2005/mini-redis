import { useRef, useState } from 'react'
import { useServerStatus } from './hooks/useServerStatus.js'
import { escapeWire, formatReplyValue } from './utils/format.js'
import { tokenizeCommand, validateCommand } from './utils/tokenize.js'

const API_BASE = (import.meta.env.VITE_API_BASE || '').replace(/\/$/, '')
const CMD_TIMEOUT_MS = 10000

const STATUS_LABEL = {
  connected: 'Connected',
  checking: 'Connecting...',
  offline: 'Offline',
}

function mapHttpError(status, parsed) {
  if (status === 429) return 'Rate limit hit, wait a moment'
  if (status === 403) return parsed?.error || 'Command not allowed'
  if (status === 502) return 'Backend unreachable'
  const detail = parsed?.error ? `: ${parsed.error}` : ''
  return `HTTP ${status}${detail}`
}

export default function App() {
  const { status, totalKeys, refreshKeyCount } = useServerStatus(API_BASE)

  const [setKey, setSetKey] = useState('greeting')
  const [setVal, setSetVal] = useState('hello-miniredis')
  const [setTtl, setSetTtl] = useState('')
  const [lookupKey, setLookupKey] = useState('greeting')
  const [rawInput, setRawInput] = useState('SET user:101 mahesh EX 60')

  const [busy, setBusy] = useState(false)
  const [lastResult, setLastResult] = useState(null)
  const [history, setHistory] = useState([])
  const [copied, setCopied] = useState(false)

  const [cmdHistory, setCmdHistory] = useState([])
  const [historyCursor, setHistoryCursor] = useState(-1)
  const draftInputRef = useRef('')
  const nextIdRef = useRef(1)

  function recordResult(entry, trackInConsoleHistory = false) {
    const item = { ...entry, id: nextIdRef.current++ }
    setLastResult(item)
    setCopied(false)
    setHistory((prev) => [item, ...prev].slice(0, 10))
    if (trackInConsoleHistory && entry.cmd) {
      setCmdHistory((prev) => [entry.cmd, ...prev].slice(0, 50))
      setHistoryCursor(-1)
    }
  }

  async function runArgs(args, trackInConsoleHistory = false) {
    if (busy) return
    const cmdText = args.join(' ')

    const validation = validateCommand(args)
    if (validation.error) {
      recordResult(
        {
          cmd: cmdText,
          reply: validation.error,
          type: 'error',
          wire: '',
          engineUs: null,
          at: new Date().toLocaleTimeString(),
        },
        trackInConsoleHistory,
      )
      return
    }

    setBusy(true)
    const controller = new AbortController()
    const timeoutId = setTimeout(() => controller.abort(), CMD_TIMEOUT_MS)

    try {
      const res = await fetch(`${API_BASE}/api/cmd`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ args }),
        signal: controller.signal,
      })

      const rawText = await res.text()
      let data = null
      try {
        data = rawText ? JSON.parse(rawText) : null
      } catch {
        data = null
      }

      if (!res.ok) {
        const message = data
          ? mapHttpError(res.status, data)
          : res.status === 502
            ? 'Backend unreachable'
            : res.status === 429
              ? 'Rate limit hit, wait a moment'
              : `HTTP ${res.status}: Unexpected non-JSON response`

        recordResult(
          {
            cmd: cmdText,
            reply: message,
            type: 'error',
            wire: '',
            engineUs: null,
            at: new Date().toLocaleTimeString(),
          },
          trackInConsoleHistory,
        )
        return
      }

      if (!data) {
        recordResult(
          {
            cmd: cmdText,
            reply: 'Invalid JSON response from server',
            type: 'error',
            wire: '',
            engineUs: null,
            at: new Date().toLocaleTimeString(),
          },
          trackInConsoleHistory,
        )
        return
      }

      recordResult(
        {
          cmd: cmdText,
          reply: data.reply,
          type: data.type,
          wire: data.wire,
          engineUs: data.engine_us,
          at: new Date().toLocaleTimeString(),
        },
        trackInConsoleHistory,
      )
      refreshKeyCount()
    } catch (err) {
      const msg =
        err.name === 'AbortError'
          ? 'Request timed out after 10s'
          : err.message || 'Network error'
      recordResult(
        {
          cmd: cmdText,
          reply: msg,
          type: 'error',
          wire: '',
          engineUs: null,
          at: new Date().toLocaleTimeString(),
        },
        trackInConsoleHistory,
      )
    } finally {
      clearTimeout(timeoutId)
      setBusy(false)
    }
  }

  function handleSetSubmit(e) {
    e.preventDefault()
    const key = setKey.trim()
    if (!key) return

    const args = ['SET', key, setVal]
    const ttlTrimmed = setTtl.trim()
    if (/^\d+$/.test(ttlTrimmed) && Number(ttlTrimmed) > 0) {
      args.push('EX', String(Number(ttlTrimmed)))
    }

    if (lookupKey.trim() === '') {
      setLookupKey(key)
    }
    runArgs(args)
  }

  function handleRawSubmit(e) {
    e.preventDefault()
    const trimmed = rawInput.trim()
    if (!trimmed) return

    const { args, error } = tokenizeCommand(trimmed)
    if (error) {
      recordResult({
        cmd: trimmed,
        reply: error,
        type: 'error',
        wire: '',
        engineUs: null,
        at: new Date().toLocaleTimeString(),
      })
      return
    }
    if (args.length) {
      runArgs(args, true)
    }
  }

  function handleRawKeyDown(e) {
    if (cmdHistory.length === 0) return

    if (e.key === 'ArrowUp') {
      e.preventDefault()
      if (historyCursor === -1) {
        draftInputRef.current = rawInput
      }
      const nextIdx = Math.min(historyCursor + 1, cmdHistory.length - 1)
      setHistoryCursor(nextIdx)
      setRawInput(cmdHistory[nextIdx])
    } else if (e.key === 'ArrowDown') {
      e.preventDefault()
      if (historyCursor <= 0) {
        setHistoryCursor(-1)
        setRawInput(draftInputRef.current)
      } else {
        const nextIdx = historyCursor - 1
        setHistoryCursor(nextIdx)
        setRawInput(cmdHistory[nextIdx])
      }
    }
  }

  async function handleCopyWire() {
    if (!lastResult?.wire || !navigator.clipboard) return
    try {
      await navigator.clipboard.writeText(lastResult.wire)
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } catch {
      setCopied(false)
    }
  }

  const trimmedLookup = lookupKey.trim()

  return (
    <div className="page">
      <header className="topbar">
        <div className="brand">
          <img className="brand-logo" src="/logo.jpg" alt="MiniRedis logo" />
          <h1>MiniRedis Playground</h1>
        </div>
        <div className="topbar-right">
          <span
            role="status"
            className={`pill ${status === 'connected' ? 'pill-ok' : 'pill-bad'}`}
          >
            {STATUS_LABEL[status] || 'Offline'}
          </span>
          <a
            className="gh-link"
            href="https://github.com/Mahesh-Yarra-2005/mini-redis"
            target="_blank"
            rel="noreferrer"
          >
            GitHub ↗
          </a>
        </div>
      </header>

      <section className="metrics-grid" aria-label="Server metrics">
        <div className="metric-card">
          <span className="metric-label">Total Keys</span>
          <span className="metric-value">
            {totalKeys !== null && totalKeys !== undefined ? totalKeys : '—'}
          </span>
        </div>
      </section>

      <main className="main-grid">
        <section className="panel">
          <h2>Quick Operations</h2>

          <form className="card-form" onSubmit={handleSetSubmit}>
            <div className="form-row">
              <label htmlFor="set-key">
                Key
                <input
                  id="set-key"
                  value={setKey}
                  onChange={(e) => setSetKey(e.target.value)}
                  placeholder="user:101"
                />
              </label>
              <label htmlFor="set-val">
                Value
                <input
                  id="set-val"
                  value={setVal}
                  onChange={(e) => setSetVal(e.target.value)}
                  placeholder="mahesh"
                />
              </label>
              <label htmlFor="set-ttl" className="ttl-field">
                TTL (s)
                <input
                  id="set-ttl"
                  type="number"
                  min="1"
                  value={setTtl}
                  onChange={(e) => setSetTtl(e.target.value)}
                  placeholder="no expiry"
                />
              </label>
            </div>
            <button
              className="btn btn-primary"
              type="submit"
              disabled={busy || !setKey.trim()}
            >
              {busy ? 'Running...' : 'SET Key'}
            </button>
          </form>

          <div className="card-form">
            <label htmlFor="lookup-key">
              Target Key (GET / TTL / DEL)
              <input
                id="lookup-key"
                value={lookupKey}
                onChange={(e) => setLookupKey(e.target.value)}
                placeholder="greeting"
              />
            </label>
            <div className="btn-row">
              <button
                className="btn"
                type="button"
                disabled={busy || !trimmedLookup}
                onClick={() => runArgs(['GET', trimmedLookup])}
              >
                GET
              </button>
              <button
                className="btn"
                type="button"
                disabled={busy || !trimmedLookup}
                onClick={() => runArgs(['TTL', trimmedLookup])}
              >
                TTL
              </button>
              <button
                className="btn btn-danger"
                type="button"
                disabled={busy || !trimmedLookup}
                onClick={() => runArgs(['DEL', trimmedLookup])}
              >
                DEL
              </button>
              <button
                className="btn"
                type="button"
                disabled={busy}
                onClick={() => runArgs(['PING'])}
              >
                PING
              </button>
            </div>
          </div>

          <h2>Raw Command Console</h2>
          <form className="raw-form" onSubmit={handleRawSubmit}>
            <label htmlFor="raw-console" className="sr-only">
              Raw Redis command
            </label>
            <input
              id="raw-console"
              className="mono-input"
              value={rawInput}
              onChange={(e) => {
                setRawInput(e.target.value)
                setHistoryCursor(-1)
              }}
              onKeyDown={handleRawKeyDown}
              placeholder='SET mykey "hello world" EX 30'
            />
            <button
              className="btn btn-primary"
              type="submit"
              disabled={busy || !rawInput.trim()}
            >
              {busy ? 'Running...' : 'Run'}
            </button>
          </form>
          <div className="chips">
            {['PING', 'SET demo 42 EX 30', 'GET demo', 'TTL demo', 'PERSIST demo'].map((c) => (
              <button
                key={c}
                type="button"
                className="chip"
                onClick={() => setRawInput(c)}
              >
                {c}
              </button>
            ))}
          </div>
        </section>

        <section className="panel" aria-live="polite">
          <h2>Execution &amp; RESP Inspector</h2>

          {lastResult ? (
            <div className="inspector">
              <div className="latency-row">
                <div className="latency-box highlight">
                  <span className="latency-label">MiniRedis Engine Time</span>
                  <span className="latency-num">
                    {lastResult.engineUs !== null ? `${lastResult.engineUs} µs` : '—'}
                  </span>
                </div>
              </div>

              <div className="output-block">
                <div className="output-header">
                  <span>Reply ({lastResult.type})</span>
                  <span>{lastResult.at}</span>
                </div>
                <pre className={lastResult.type === 'error' ? 'err-text' : 'ok-text'}>
                  {formatReplyValue(lastResult.reply, lastResult.type)}
                </pre>
              </div>

              {lastResult.wire && (
                <div className="output-block">
                  <div className="output-header">
                    <span>RESP Wire Protocol Sent</span>
                    <button
                      type="button"
                      className="btn-copy"
                      onClick={handleCopyWire}
                    >
                      {copied ? 'Copied' : 'Copy'}
                    </button>
                  </div>
                  <pre className="wire-text">{escapeWire(lastResult.wire)}</pre>
                </div>
              )}
            </div>
          ) : (
            <div className="empty-state">
              Run any command on the left to inspect MiniRedis&apos;s sub-millisecond engine latency
              and raw RESP wire payload.
            </div>
          )}

          <h2 style={{ marginTop: '1.25rem' }}>Recent History</h2>
          <div className="history-list">
            {history.length === 0 ? (
              <p className="muted">No commands executed yet.</p>
            ) : (
              history.map((h) => (
                <button
                  key={h.id}
                  type="button"
                  className="history-item"
                  onClick={() => setRawInput(h.cmd)}
                  title="Load command into console"
                >
                  <code>{h.cmd}</code>
                  <span className="history-meta">
                    {h.engineUs !== null ? `${h.engineUs} µs` : 'err'} &rarr;{' '}
                    {formatReplyValue(h.reply, h.type)}
                  </span>
                </button>
              ))
            )}
          </div>
        </section>
      </main>
    </div>
  )
}
