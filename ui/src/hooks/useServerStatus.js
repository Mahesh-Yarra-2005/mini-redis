import { useCallback, useEffect, useRef, useState } from 'react'

const POLL_INTERVAL_MS = 10000

export function useServerStatus(apiBase) {
  const [status, setStatus] = useState('checking') // 'checking' | 'connected' | 'offline'
  const [totalKeys, setTotalKeys] = useState(null)

  const healthAbortRef = useRef(null)
  const healthReqIdRef = useRef(0)
  const infoAbortRef = useRef(null)
  const infoReqIdRef = useRef(0)

  const checkHealth = useCallback(async () => {
    if (healthAbortRef.current) {
      healthAbortRef.current.abort()
    }
    const controller = new AbortController()
    healthAbortRef.current = controller
    const reqId = ++healthReqIdRef.current

    try {
      const res = await fetch(`${apiBase}/health`, { signal: controller.signal })
      if (reqId !== healthReqIdRef.current) return

      if (res.status === 429) {
        // Keep previous status on rate limit.
        return
      }
      if (res.status >= 500) {
        setStatus('offline')
        return
      }
      if (res.ok) {
        setStatus('connected')
      }
    } catch (err) {
      if (err.name === 'AbortError') return
      if (reqId !== healthReqIdRef.current) return
      setStatus('offline')
    }
  }, [apiBase])

  const refreshKeyCount = useCallback(async () => {
    if (infoAbortRef.current) {
      infoAbortRef.current.abort()
    }
    const controller = new AbortController()
    infoAbortRef.current = controller
    const reqId = ++infoReqIdRef.current

    try {
      const res = await fetch(`${apiBase}/api/info`, { signal: controller.signal })
      if (reqId !== infoReqIdRef.current) return
      if (!res.ok) {
        // Do not flip status pill to offline on /api/info failure or 429.
        return
      }
      const data = await res.json()
      if (reqId !== infoReqIdRef.current) return
      const keys = data?.sections?.Keyspace?.keys
      if (keys !== undefined && keys !== null) {
        setTotalKeys(keys)
      }
    } catch (err) {
      if (err.name === 'AbortError') return
      // Keep previous status and totalKeys on transient info error.
    }
  }, [apiBase])

  useEffect(() => {
    let intervalId = null

    const startPolling = () => {
      if (intervalId !== null) return
      intervalId = setInterval(() => {
        if (!document.hidden) {
          checkHealth()
        }
      }, POLL_INTERVAL_MS)
    }

    const stopPolling = () => {
      if (intervalId !== null) {
        clearInterval(intervalId)
        intervalId = null
      }
    }

    const handleVisibilityChange = () => {
      if (document.hidden) {
        stopPolling()
        if (healthAbortRef.current) {
          healthAbortRef.current.abort()
        }
      } else {
        checkHealth()
        startPolling()
      }
    }

    if (!document.hidden) {
      checkHealth()
      refreshKeyCount()
      startPolling()
    }

    document.addEventListener('visibilitychange', handleVisibilityChange)

    return () => {
      stopPolling()
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      if (healthAbortRef.current) healthAbortRef.current.abort()
      if (infoAbortRef.current) infoAbortRef.current.abort()
    }
  }, [checkHealth, refreshKeyCount])

  return { status, totalKeys, refreshKeyCount }
}
