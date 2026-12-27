

\# Tomato Live: Order Dispatch and Live Tracking Backend



\## Overview



Tomato does 50,000 orders a day in one city. When food is ready, the nearest free rider must be assigned within seconds.



No order may go to two riders, no rider may take more than they can carry, and customers must see the rider move live with an ETA.



Build the backend. A frontend is optional; the API is what we test.



\## Architecture Expected



\- Order API.

\- An asynchronous dispatch worker driven by a queue (never inside the HTTP request).

\- Rider location ingestion (pings every 5 seconds).

\- A realtime gateway (WebSocket or SSE) for tracking.

\- One deployable with clear modules is fine.



\## Required API Contract



\- POST /api/orders (with an Idempotency-Key header)

\- POST /api/orders/:id/status

\- POST /api/riders/:id/location

\- POST /api/riders/:id/offers/:offerId/accept

\- GET /api/orders/:id

\- GET /api/orders/:id/track (SSE) or a WebSocket channel documented in the README.

\- OpenAPI documentation at /docs.



\## Automated Evaluation Test Hooks



Keep these contracts exactly as specified.



\### Actor Creation



POST /api/eval/actors



Request:



{

&#x20; "riders": n,

&#x20; "restaurants": n,

&#x20; "customers": n,

&#x20; "near": {

&#x20;   "lat": latitude,

&#x20;   "lng": longitude

&#x20; },

&#x20; "rider\_capacity": 2

}



Response:



{

&#x20; "riders": \[

&#x20;   {"id": "...", "token": "...", "capacity": 2}

&#x20; ],

&#x20; "restaurants": \[

&#x20;   {"id": "...", "token": "..."}

&#x20; ],

&#x20; "customers": \[

&#x20;   {"id": "...", "token": "..."}

&#x20; ]

}



Enable this endpoint with an environment flag on the deployment.



\### Rider Offers



GET /api/riders/:id/offers



Response:



{

&#x20; "offers": \[

&#x20;   {

&#x20;     "offer\_id": "...",

&#x20;     "order\_id": "..."

&#x20;   }

&#x20; ]

}



\### Payment Webhook



POST /api/payments/webhook



Request:



{

&#x20; "id": "...",

&#x20; "type": "payment.succeeded",

&#x20; "data": {

&#x20;   "order\_id": "...",

&#x20;   "amount": 100

&#x20; }

}



Header:



X-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>



Set the webhook secret on the deployment to:



whsec\_aiopen\_r2\_test



Use an environment variable for this secret.



\### Order JSON



Order JSON must include:



\- id

\- status

\- total



\## Mandatory Requirements



\### M1: Authentication and Roles



\- Customer, restaurant, rider and admin roles.

\- JWT authentication.

\- Input validation.

\- One consistent error format.



\### M2: Order State Machine



Only legal transitions are allowed:



PLACED -> ACCEPTED -> READY -> PICKED\_UP -> DELIVERED



\- Implement cancellation rules.

\- Implement idempotent order creation.



\### M3: Rider Locations



\- High-frequency location pings stored efficiently.

\- Use Redis GEO, PostGIS or a similar technology.

\- Riders silent for 60 seconds go offline.



\### M4: Dispatch



\- When an order becomes READY, offer it to the nearest available rider within a radius.

\- The rider must accept within 30 seconds.

\- If the offer expires, move to the next rider.

\- Dispatch must be safe under parallel execution.

\- Never assign two riders to one order.

\- Never exceed a rider's capacity.



\### M5: Live Tracking



\- Customers subscribe to their orders.

\- Receive rider location and order status in real time.

\- Provide an ETA that updates.



\### M6: Payments



\- A mock provider sends a signed webhook.

\- Verify the webhook signature.

\- Process webhooks idempotently.

\- Only accept the order after payment succeeds.



\### M7: AI Support



POST /api/support/ask



\- Answer "Where is my order?"

\- Answer "Why is it late?"

\- Retrieve real order data through tool calls.

\- Never invent an order status.

\- Classify delay reasons for operations teams.



\## Good-to-Have Requirements



\### G1: Integration Tests



Integration tests for dispatch race conditions.



\### G2: Simulator



A simulator script that creates:



\- 200 orders.

\- 100 moving riders.



\## Bonus Features



\- Batch two orders on one route to one rider.

\- Surge-aware assignment.

\- Rate limiting.



\## Evaluation Checklist



| Area | Evaluation Criteria | Points |

|---|---|---|

| API design and auth | Roles, validation, errors, documentation | 10 |

| State machine and idempotency | Illegal transitions rejected, no duplicate orders | 15 |

| Location store | Efficient writes, nearest-rider queries, offline detection | 10 |

| Dispatch under concurrency | 100 riders, 300 orders in 2 minutes, zero double assignment | 20 |

| Realtime tracking and ETA | Events arrive, ETA sensible | 15 |

| Payment webhook | Forged and replayed webhooks rejected | 10 |

| AI support | Grounded answers, no invented status | 10 |

| Engineering | Tests, deployment, documentation | 10 |

| Bonus | Any bonus feature, working live | +30 |



Maximum base score: 100 points.



Maximum score including bonus: 130 points.



\## Walkthrough Questions



Be prepared to explain:



1\. How do you prevent double assignment?

2\. What happens when a rider accepts after the timeout?

3\. How do location writes scale?



\## Submission Requirements



\- GitHub repository must be public.

\- Repository must be created after the brief unlocks.

\- Backend must be deployed and accessible for automated evaluation.

\- Automated evaluation hooks must match the specified contracts exactly.



