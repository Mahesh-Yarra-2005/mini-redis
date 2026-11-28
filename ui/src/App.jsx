import { useEffect, useState, useCallback } from 'react'

const API_BASE = (import.meta.env.VITE_API_BASE || '').replace(/\/$/, '')

function tokenizeCommand(input) {
  const args = []
  let current = ''
  let quote = null
  for (let i = 0; i < input.length; i++) {
    const ch = input[i]
    if (quote) {
      if (ch === quote) {
        quote = null
      } else {
        current += ch
      }
    } else if (ch === '"' || ch === "'") {
      quote = ch
    } else if (/\s/.test(ch)) {
      if (current.length > 0) {
        args.push(current)
        current = ''
      }
    } else {
      current += ch
    }
  }
  if (current.length > 0) args.push(current)
  return args
}

function escapeWire(wire) {
  if (!wire) return ''
  return wire.replace(/\r\n/g, '\\r\\n\n').trimEnd()
}

function formatReplyValue(reply, type) {
  if (type === 'null_bulk' || reply === null) return '(nil)'
  if (type === 'error') return `(error) ${reply}`
  if (type === 'integer') return `(integer) ${reply}`
  if (type === 'bulk_string') return `"${reply}"`
  return String(reply)
}

export default function App() {
  const [health, setHealth] = useState({ status: 'checking', pool_size: 16 })
  const [info, setInfo] = useState(null)

  const [setKey, setSetKey] = useState('greeting')
  const [setVal, setSetVal] = useState('hello-miniredis')
  const [setTtl, setSetTtl] = useState('120')
  const [lookupKey, setLookupKey] = useState('greeting')
  const [rawInput, setRawInput] = useState('SET user:101 mahesh EX 60')

  const [busy, setBusy] = useState(false)
  const [lastResult, setLastResult] = useState(null)
  const [history, setHistory] = useState([])

  const fetchInfo = useCallback(async () => {
    try {
      const [hRes, iRes] = await Promise.all([
        fetch(`${API_BASE}/health`),
        fetch(`${API_BASE}/api/info`),
      ])
      if (hRes.ok) {
        setHealth(await hRes.json())
      } else {
        setHealth({ status: 'offline' })
      }
      if (iRes.ok) {
        setInfo(await iRes.json())
      }
    } catch {
      setHealth({ status: 'offline' })
    }
  }, [])

  useEffect(() => {
    fetchInfo()
    const id = setInterval(fetchInfo, 3000)
    return () => clearInterval(id)
  }, [fetchInfo])

  async function runArgs(args) {
    if (!args.length || busy) return
    setBusy(true)
    const t0 = performance.now()
    try {
      const res = await fetch(`${API_BASE}/api/cmd`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ args }),
      })
      const rttMs = +(performance.now() - t0).toFixed(1)
      const data = await res.json()
      if (!res.ok) {
        const errObj = {
          cmd: args.join(' '),
          reply: data.error || `HTTP ${res.status}`,
          type: 'error',
          wire: '',
          engineUs: null,
          rttMs,
          at: new Date().toLocaleTimeString(),
        }
        setLastResult(errObj)
        setHistory((prev) => [errObj, ...prev].slice(0, 10))
      } else {
        const okObj = {
          cmd: args.join(' '),
          reply: data.reply,
          type: data.type,
          wire: data.wire,
          engineUs: data.engine_us,
          rttMs,
          at: new Date().toLocaleTimeString(),
        }
        setLastResult(okObj)
        setHistory((prev) => [okObj, ...prev].slice(0, 10))
        fetchInfo()
      }
    } catch (err) {
      setLastResult({
        cmd: args.join(' '),
        reply: err.message || 'Network error',
        type: 'error',
        wire: '',
        engineUs: null,
        rttMs: +(performance.now() - t0).toFixed(1),
        at: new Date().toLocaleTimeString(),
      })
    } finally {
      setBusy(false)
    }
  }

  function handleSetSubmit(e) {
    e.preventDefault()
    if (!setKey.trim()) return
    const args = ['SET', setKey.trim(), setVal]
    const ttlNum = parseInt(setTtl, 10)
    if (!Number.isNaN(ttlNum) && ttlNum > 0) {
      args.push('EX', String(ttlNum))
    }
    setLookupKey(setKey.trim())
    runArgs(args)
  }

  function handleRawSubmit(e) {
    e.preventDefault()
    const args = tokenizeCommand(rawInput.trim())
    if (args.length) runArgs(args)
  }

  const stats = info?.sections?.Stats || {}
  const keyspace = info?.sections?.Keyspace || {}
  const persist = info?.sections?.Persistence || {}
  const server = info?.sections?.Server || {}

  return (
    <div className="page">
      <header className="topbar">
        <div className="brand">
          <span className="logo-dot" />
          <div>
            <h1>MiniRedis Playground</h1>
            <p className="subtitle">
              16-Shard Go LRU Cache &bull; AOF Persistence &bull; Co-located HTTP/2 Gateway
            </p>
          </div>
        </div>
        <div className="topbar-right">
          <span className={`pill ${health.status === 'ok' ? 'pill-ok' : 'pill-bad'}`}>
            {health.status === 'ok'
              ? `Connected (Pool: ${health.pool_size})`
              : health.status === 'checking'
                ? 'Connecting...'
                : 'Offline'}
          </span>
          <a
            className="gh-link"
            href="https://github.com/Mahesh-Yarra-2005/mini-redis"
            target="_blank"
            rel="noreferrer"
          >
            GitHub &nearr;
          </a>
        </div>
      </header>

      <section className="metrics-grid">
        <div className="metric-card">
          <span className="metric-label">Total Keys</span>
          <span className="metric-value">{keyspace.keys ?? '—'}</span>
          <span className="metric-sub">{keyspace.shards ?? 16} LRU shards</span>
        </div>
        <div className="metric-card">
          <span className="metric-label">Commands Processed</span>
          <span className="metric-value">{stats.total_commands_processed ?? '—'}</span>
          <span className="metric-sub">Hit ratio: {stats.keyspace_hit_ratio ?? '—'}</span>
        </div>
        <div className="metric-card">
          <span className="metric-label">Persistence</span>
          <span className="metric-value">
            {persist.aof_enabled === '1' ? `AOF (${persist.aof_fsync})` : 'Snapshot'}
          </span>
          <span className="metric-sub">
            {persist.aof_current_size ? `${persist.aof_current_size} bytes` : 'appendonly.aof'}
          </span>
        </div>
        <div className="metric-card">
          <span className="metric-label">Server Uptime</span>
          <span className="metric-value">
            {server.uptime_in_seconds ? `${server.uptime_in_seconds}s` : '—'}
          </span>
          <span className="metric-sub">
            {info ? `INFO engine: ${info.engine_us} µs` : 'Waiting...'}
          </span>
        </div>
      </section>

      <main className="main-grid">
        <section className="panel">
          <h2>Quick Operations</h2>

          <form className="card-form" onSubmit={handleSetSubmit}>
            <div className="form-row">
              <label>
                Key
                <input
                  value={setKey}
                  onChange={(e) => setSetKey(e.target.value)}
                  placeholder="user:101"
                  maxLength={256}
                />
              </label>
              <label>
                Value
                <input
                  value={setVal}
                  onChange={(e) => setSetVal(e.target.value)}
                  placeholder="mahesh"
                  maxLength={512}
                />
              </label>
              <label className="ttl-field">
                TTL (s)
                <input
                  type="number"
                  min="0"
                  value={setTtl}
                  onChange={(e) => setSetTtl(e.target.value)}
                  placeholder="optional"
                />
              </label>
            </div>
            <button className="btn btn-primary" type="submit" disabled={busy}>
              SET Key
            </button>
          </form>

          <div className="card-form">
            <label>
              Target Key (GET / TTL / DEL)
              <input
                value={lookupKey}
                onChange={(e) => setLookupKey(e.target.value)}
                placeholder="greeting"
              />
            </label>
            <div className="btn-row">
              <button
                className="btn"
                type="button"
                disabled={busy}
                onClick={() => runArgs(['GET', lookupKey.trim()])}
              >
                GET
              </button>
              <button
                className="btn"
                type="button"
                disabled={busy}
                onClick={() => runArgs(['TTL', lookupKey.trim()])}
              >
                TTL
              </button>
              <button
                className="btn btn-danger"
                type="button"
                disabled={busy}
                onClick={() => runArgs(['DEL', lookupKey.trim()])}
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
            <input
              className="mono-input"
              value={rawInput}
              onChange={(e) => setRawInput(e.target.value)}
              placeholder='SET mykey "hello world" EX 30'
            />
            <button className="btn btn-primary" type="submit" disabled={busy}>
              Run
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

        <section className="panel">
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
                <div className="latency-box">
                  <span className="latency-label">Browser Network RTT</span>
                  <span className="latency-num">{lastResult.rttMs} ms</span>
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
              history.map((h, i) => (
                <div key={i} className="history-item">
                  <code>{h.cmd}</code>
                  <span className="history-meta">
                    {h.engineUs !== null ? `${h.engineUs} µs` : 'err'} &rarr;{' '}
                    {formatReplyValue(h.reply, h.type)}
                  </span>
                </div>
              ))
            )}
          </div>
        </section>
      </main>
    </div>
  )
}
