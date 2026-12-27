// Only served with the synthetic actor route. This fixed PUBLIC fixture
// comes from REQUIREMENTS.md, never from the server's runtime configuration.
const publicFixture = "whsec_aiopen_r2_test"
const el = id => document.getElementById(id)
let selectToken

async function sign(body) {
  if (!crypto.subtle) throw new Error("Mock signing requires HTTPS or loopback")
  const utf8 = new TextEncoder()
  const key = await crypto.subtle.importKey("raw", utf8.encode(publicFixture),
    {name: "HMAC", hash: "SHA-256"}, false, ["sign"])
  const t = Math.floor(Date.now() / 1000)
  const digest = await crypto.subtle.sign("HMAC", key, utf8.encode(t + "." + body))
  const hex = Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, "0")).join("")
  return "t=" + t + ",v1=" + hex
}

function shortcuts(actors) {
  el("session").hidden = false
  el("identity").textContent = "Choose a newly provisioned actor"
  for (const button of document.querySelectorAll("[data-role]")) {
    const actor = actors[button.dataset.role][0]
    button.disabled = !actor
    button.onclick = () => {
      selectToken(actor.token)
      el("identity").textContent = button.textContent + " · " + actor.id
    }
  }
  if (actors.riders.length && !ride) el("rider-id").value = actors.riders[0].id
}

export async function prepare(request, path) {
  if (path === "/api/eval/actors") {
    request.userFetch = async (url, options) => {
      const response = await fetch(url, options)
      if (response.ok) shortcuts(await response.clone().json())
      return response
    }
  }
  if (path === "/api/payments/webhook" && request.headers["X-Signature"] === "auto") {
    if (typeof request.body !== "string") request.body = JSON.stringify(request.body)
    request.headers["X-Signature"] = await sign(request.body)
  }
}

let ride
function stop(message = "Stopped") {
  if (ride) {
    clearTimeout(ride.timer)
    ride.controller.abort()
    ride = null
  }
  for (const input of el("ride").querySelectorAll("input")) input.disabled = false
  el("start").disabled = false
  el("stop").disabled = true
  el("progress").textContent = message
}

function move(jwt) {
  if (!jwt) return stop("Supply a rider JWT or authorize first")
  const path = "/api/riders/" + encodeURIComponent(el("rider-id").value.trim()) + "/location"
  const lat = el("lat").valueAsNumber
  const lng = el("lng").valueAsNumber
  for (const input of el("ride").querySelectorAll("input")) input.disabled = true
  el("start").disabled = true
  el("stop").disabled = false
  const run = {controller: new AbortController()}
  ride = run
  let count = 0
  async function ping() {
    const started = performance.now()
    const point = {
      lat: lat + (lat > 0 ? -1 : 1) * count * 0.0001,
      lng: lng + (lng > 0 ? -1 : 1) * count * 0.0001
    }
    try {
      const response = await fetch(path, {
        method: "POST", headers: {"Content-Type": "application/json", Authorization: "Bearer " + jwt},
        body: JSON.stringify(point), redirect: "error", credentials: "omit",
        signal: AbortSignal.any([run.controller.signal, AbortSignal.timeout(5000)])
      })
      if (ride !== run) return
      if (!response.ok) return stop("Stopped · HTTP " + response.status)
      const elapsed = Math.round(performance.now() - started)
      el("progress").textContent = ++count + " sent · HTTP " + response.status + " · " + elapsed + " ms"
      if (count >= 60) return stop("Completed 60 updates")
      run.timer = setTimeout(ping, 5000 - elapsed)
    } catch {
      if (ride === run) stop("Stopped · Request failed")
    }
  }
  ping()
}

export function setup(spec, token, authorize) {
  // Only the local editor accepts this shortcut. On the wire the original
  // OpenAPI pattern and normal server signature verification still apply.
  const parameter = spec.paths["/api/payments/webhook"].post.parameters[0]
  parameter.schema.pattern = "^(auto|" + parameter.schema.pattern.slice(1, -1) + ")$"
  parameter.example = "auto"
  parameter.description = "Use auto to sign exactly what you send with the public assessment value (HTTPS or loopback). A manual signature is sent unchanged."
  selectToken = authorize
  el("ride").onsubmit = event => {
    event.preventDefault()
    if (!ride) move(el("rider-token").value.trim() || token())
  }
  el("stop").onclick = () => stop()
  window.addEventListener("pagehide", () => stop())
}
