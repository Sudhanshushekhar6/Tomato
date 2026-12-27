# Working on Tomato Live

Read [REQUIREMENTS.md](REQUIREMENTS.md) in full before changing behavior. It controls the assessment contract. Follow the design in this order:

1. [Architecture](docs/ARCHITECTURE.md) and [schema](docs/DATABASE_DESIGN.md)
2. [HTTP contracts](docs/API_DESIGN.md) and [dispatch protocol](docs/DISPATCH_DESIGN.md)
3. [Implementation phases](docs/IMPLEMENTATION_PLAN.md), [tests](docs/TESTING_STRATEGY.md) and [traceability](docs/REQUIREMENTS_TRACEABILITY.md)

Keep the Go/Gin modular monolith and its queue worker. Keep dispatch out of HTTP. PostgreSQL owns assignments, capacity, payment and lifecycle. Preserve transaction boundaries, lock order, database constraints and recovery paths. Update designs, OpenAPI, traceability and tests with any approved behavior change. Flag conflicts with the brief before changing a contract.

- Preserve paths, methods, casing, JSON shapes, headers, raw webhook bytes, deployment settings and evaluation hooks. Never add an evaluator prerequisite silently.
- Check git status before editing. Keep changes scoped. Preserve unrelated and untracked work. Do not commit, push, publish or deploy without explicit approval.
- Keep credentials in environment variables or a secret store. Never commit real secrets, .env files, tokens, request bodies or location logs. The brief's public mock value is for isolated evaluation only.
- After changes run relevant tests. Once the Go module exists run gofmt on touched Go files, go vet ./..., go test ./... and go test -race ./... on supported systems. Run the integration suite against disposable PostgreSQL and Redis for storage, API or worker changes. Exercise the load profiles for dispatch changes. Never reset shared data.
- For documentation changes check links, examples, diagrams and contract coverage. Report what changed, checks actually run, failures and any checks skipped with reasons. Never claim an unrun test passed.
