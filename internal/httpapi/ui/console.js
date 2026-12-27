import {setupTracking, stream} from "/docs?asset=tracking.js"

const el = id => document.getElementById(id)
el("origin").textContent = location.origin
let ui
const token = () => ui.authSelectors.authorized().getIn(["Bearer", "value"])

async function start() {
  const response = await fetch("/openapi.json", {redirect: "error", credentials: "omit"})
  if (!response.ok) throw new Error("Specification unavailable")
  const spec = await response.json()
  const assessment = el("assessment") && await import("/docs?asset=assessment.js")
  if (assessment) assessment.setup(spec, token, jwt => ui.preauthorizeApiKey("Bearer", jwt))
  setupTracking(token)

  ui = SwaggerUIBundle({
    spec,
    dom_id: "#swagger",
    layout: "BaseLayout",
    validatorUrl: null,
    queryConfigEnabled: false,
    persistAuthorization: false,
    displayRequestDuration: true,
    defaultModelsExpandDepth: -1,
    filter: true,
    // Keep bearer tokens out of generated copyable shell commands.
    plugins: [() => ({components: {curl: () => null}})],
    async requestInterceptor(request) {
      const url = new URL(request.url, location.href)
      if (url.origin !== location.origin) throw new Error("Use the current origin")
      request.redirect = "error"
      request.credentials = "omit"
      request.cache = "no-store"
      if (/^\/api\/orders\/[^/]+\/track$/.test(url.pathname)) {
        el("tracker").open = true
        el("tracker").scrollIntoView()
        el("customer-token").value = ""
        request.userFetch = stream
      }
      if (assessment) await assessment.prepare(request, url.pathname)
      return request
    }
  })
  // Clear credentials and responses on back/forward cache restoration.
  window.addEventListener("pageshow", event => { if (event.persisted) location.reload() })
}

start().catch(() => { el("swagger").textContent = "Unable to load the API reference. Reload to retry." })
