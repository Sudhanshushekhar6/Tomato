const el = id => document.getElementById(id)
let active

function controls(busy, message) {
  for (const input of el("track").querySelectorAll("input")) input.disabled = busy
  el("connect").disabled = busy
  el("disconnect").disabled = !busy
  el("connection").textContent = message
}

function disconnect(message = "Disconnected") {
  active?.abort()
  active = null
  controls(false, message)
}

function record(frame) {
  const data = frame.match(/^data: (.+)$/m)
  if (!data) return // SSE heartbeat
  const event = JSON.parse(data[1])
  const id = frame.match(/^id: (\d+)$/m)
  if (id) el("cursor").value = id[1]
  if (event.status) el("status").textContent = event.status
  // Replayed order versions have no historical position or estimate.
  if ("rider" in event) {
    const rider = event.rider
    el("position").textContent = rider ? rider.lat + ", " + rider.lng : "—"
    el("arrival").textContent = [event.eta, event.eta_reason].filter(Boolean).join(" · ")
  }
  const line = document.createElement("div")
  line.textContent = frame + "\n\n"
  const history = el("history")
  history.prepend(line)
  if (history.children.length > 80) history.lastElementChild.remove()
}

// Return the first real event to Swagger, then consume the same connection
// incrementally. Swagger's default response.text() waits for EOF.
export async function stream(url, options) {
  disconnect()
  const controller = new AbortController()
  active = controller
  const {signal} = controller
  const headers = new Headers(options.headers)
  el("order-id").value = decodeURIComponent(new URL(url, location.href).pathname.split("/")[3])
  el("cursor").value = headers.get("Last-Event-ID") || ""
  for (const key of ["status", "position", "arrival"]) el(key).textContent = "—"
  el("history").replaceChildren()
  el("headers").textContent = ""
  controls(true, "Connecting…")
  const start = performance.now()
  try {
    const response = await fetch(url, {headers, signal, redirect: "error", cache: "no-store", credentials: "omit"})
    signal.throwIfAborted()
    const result = "HTTP " + response.status + " · " + Math.round(performance.now() - start) + " ms to headers"
    el("headers").textContent = Array.from(response.headers, ([k, v]) => k + ": " + v).join("\n")
    if (!response.ok || !response.headers.get("content-type")?.startsWith("text/event-stream")) {
      const body = await response.text()
      signal.throwIfAborted()
      el("history").textContent = body
      disconnect(result + " · Closed")
      return new Response(body, response)
    }

    controls(true, result + " · Connected")
    const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
    let buffer = ""
    async function next() {
      while (!buffer.includes("\n\n")) {
        const {value, done} = await reader.read()
        signal.throwIfAborted()
        if (done) return null
        buffer += value
        if (buffer.length > 131072) throw new Error("Unexpected stream size")
      }
      const stop = buffer.indexOf("\n\n") + 2
      const frame = buffer.slice(0, stop)
      buffer = buffer.slice(stop)
      record(frame)
      return frame
    }
    const first = await next()
    if (!first) throw new Error("No snapshot")
    async function follow() {
      try {
        while (await next() !== null) { /* read until EOF */ }
        if (controller === active) disconnect(result + " · Closed")
      } catch {
        if (controller === active) disconnect(result + " · Interrupted")
      } finally {
        reader.releaseLock()
      }
    }
    void follow()
    return new Response(first, response)
  } catch (error) {
    if (controller === active) disconnect("Connection failed")
    throw error
  }
}

export function setupTracking(token) {
  el("disconnect").onclick = () => disconnect()
  el("order-id").oninput = () => { el("cursor").value = "" }
  el("track").onsubmit = async event => {
    event.preventDefault()
    const id = encodeURIComponent(el("order-id").value.trim())
    const jwt = el("customer-token").value.trim() || token()
    const headers = {Accept: "text/event-stream"}
    if (jwt) headers.Authorization = "Bearer " + jwt
    if (el("cursor").value) headers["Last-Event-ID"] = el("cursor").value
    try {
      await stream("/api/orders/" + id + "/track", {headers})
    } catch { /* connection state is displayed in the panel */ }
  }
  window.addEventListener("pagehide", () => disconnect())
}
