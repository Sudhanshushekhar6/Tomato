// Run only against a fresh loopback assessment stack. No traces, screenshots,
// credentials or response bodies are printed by this test.
const {chromium} = require("playwright")
const assert = require("node:assert/strict")
const port = process.argv[2]
assert(/^\d{1,5}$/.test(port), "Pass the local evaluation port")
const base = "http://127.0.0.1:" + port
let step = "launch"

async function run(browser) {
  const page = await browser.newPage()
  page.setDefaultTimeout(30000)
  const errors = []
  page.on("pageerror", () => errors.push("script"))
  await page.route("**/*", route => {
    if (new URL(route.request().url()).origin === base) return route.continue()
    errors.push("external request")
    return route.abort()
  })
  const find = s => page.locator(s)
  const click = s => find(s).click()
  const role = name => click('[data-role="' + name + '"]')
  const waitText = (selector, text) => find(selector).filter({hasText: text}).waitFor()
  const op = id => find('.opblock[id$="-' + id + '"]')
  async function send(id, status, fields = [], data) {
    step = id
    const box = op(id)
    if (!(await box.locator(".opblock-body").isVisible())) await box.locator(".opblock-summary-control").click()
    if (!(await box.locator("button.execute").isVisible())) await box.locator(".try-out__btn").click()
    for (const [index, value] of fields.entries()) await box.locator(".parameters input").nth(index).fill(value)
    if (data) await box.locator("textarea.body-param__text").fill(JSON.stringify(data, null, 2))
    const [reply] = await Promise.all([
      page.waitForResponse(r => r.request().resourceType() === "fetch" && !r.url().includes("?asset=")
        && (id === "updateLocation" || !r.url().endsWith("/location"))),
      box.locator("button.execute").click()
    ])
    console.log(id, reply.status())
    assert.equal(reply.status(), status)
    assert(reply.headers()["x-request-id"])
    await box.locator(".live-responses-table .response-col_status").filter({hasText: String(status)}).first().waitFor()
    if (reply.headers()["content-type"]?.includes("application/json")) return reply.json()
  }

  step = "load docs"
  assert.equal((await page.goto(base + "/docs")).status(), 200)
  await op("createActors").waitFor()
  assert.equal(await find(".opblock").count(), 14)
  for (const width of [390, 1280]) {
    await page.setViewportSize({width, height: 850})
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  }
  for (const id of ["live", "ready", "docs", "openAPI"]) await send(id, 200)
  const near = {lat: 12.97, lng: 72 + Math.random() * 10}
  const {customers, restaurants, riders} = await send("createActors", 200, [],
    {customers: 1, restaurants: 1, riders: 1, near, rider_capacity: 2})
  const rider = riders[0].id
  const body = {restaurant_id: restaurants[0].id, total: 100, dropoff: {lat: 12.98, lng: near.lng}}
  await send("createOrder", 401, ["browser-1"], body)

  step = "bearer dialog"
  await click(".auth-wrapper .authorize")
  await find(".dialog-ux input").fill(customers[0].token)
  await click(".dialog-ux .authorize")
  await click(".dialog-ux .btn-done")
  const {id} = await send("createOrder", 201)
  assert.equal((await send("createOrder", 201)).id, id)
  assert.equal((await send("getOrder", 200, [id])).status, "PLACED")
  await role("restaurants")
  await send("changeStatus", 409, [id], {status: "ACCEPTED"})
  const payment = {id: "payment-" + id, type: "payment.succeeded", data: {order_id: id, amount: 100}}
  await send("paymentWebhook", 401, ["t=1,v1=" + "0".repeat(64)], payment)
  await send("paymentWebhook", 200, ["auto"], payment)
  await send("paymentWebhook", 409)
  assert.equal((await send("changeStatus", 200)).status, "ACCEPTED")

  await role("riders")
  await send("updateLocation", 204, [rider], near)
  step = "rider simulation"
  await click("#movement > summary")
  await find("#lng").fill(String(near.lng))
  await click("#start")
  await waitText("#progress", "sent")
  await role("restaurants")
  await send("changeStatus", 200, [id], {status: "READY"})
  await send("listOffers", 403, [rider])
  await role("riders")
  let offer
  for (let i = 0; i < 10 && !offer; i++) {
    await page.waitForTimeout(400)
    offer = (await send("listOffers", 200, [rider])).offers.find(o => o.order_id === id)
  }
  assert(offer)
  await send("acceptOffer", 200, [rider, offer.offer_id])
  await role("customers")
  await send("trackOrder", 200, [id])
  step = "snapshot and movement"
  await waitText("#history", "event: snapshot")
  await waitText("#history", "event: location")
  await waitText("#arrival", "ESTIMATED")
  await waitText("#status", "READY")
  assert((await find("#position").textContent()).includes(","))
  const cursor = await find("#cursor").inputValue()
  assert(cursor)
  await click("#disconnect")
  await role("riders")
  await send("changeStatus", 200, [id], {status: "PICKED_UP"})
  step = "replay"
  await find("#customer-token").fill(customers[0].token)
  const [request] = await Promise.all([page.waitForRequest("**/track"), click("#connect")])
  assert.equal(request.headers()["last-event-id"], cursor)
  await waitText("#history", "event: order")
  await waitText("#history", "event: snapshot")
  await waitText("#status", "PICKED_UP")
  await role("customers")
  for (const question of ["Where is my order?", "Why is my order late?", "When will my order arrive?", "Has my rider picked up the order?"]) {
    const answer = await send("askSupport", 200, [], {question, order_id: id})
    assert(answer.answer && answer.status === "PICKED_UP" && answer.eta && "delay_reason" in answer)
  }
  await role("riders")
  await send("changeStatus", 200, [id], {status: "DELIVERED"})
  step = "stream cleanup"
  await waitText("#status", "DELIVERED")
  await waitText("#connection", "Closed")
  await click("#stop")
  await role("customers")
  const other = await send("createOrder", 201, ["browser-2"], body)
  assert.equal((await send("changeStatus", 200, [other.id], {status:"CANCELLED",reason:"Test complete"})).status, "CANCELLED")
  step = "session isolation"
  assert(await page.evaluate(() => !localStorage.getItem("authorized") && !sessionStorage.getItem("authorized")))
  await page.reload()
  await send("getOrder", 401, [id])
  assert.equal(errors.length, 0)
  console.log("PASS lifecycle, SSE, authorization and cancellation")
}

async function main() {
  const browser = await chromium.launch({channel: "chrome"})
  try { await run(browser) } finally { await browser.close() }
}
main().catch(error => {
  console.error("FAIL", step, error.name, error.stack.match(/swagger-smoke\.cjs:\d+/)?.[0] || "")
  process.exitCode = 1
})
