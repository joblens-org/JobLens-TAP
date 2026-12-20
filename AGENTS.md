# Repository Guidelines

## Project Structure & Module Organization

JobLensSpectra combines a Go backend with a Vue 3/TypeScript frontend.

- `backend/cmd/joblens/`: main service entry point; `cmd/server/` retains TAP compatibility.
- `backend/internal/`: API handlers, services, authentication, storage, and collectors. Package tests live alongside code; integration tests and golden fixtures are in `backend/tests/`.
- `frontend/src/`: `views/`, reusable `components/`, `composables/`, API clients in `api/`, and chart/stream logic in `domain/`. Styles live in `src/styles/`; static files live in `public/`.
- `docs/contracts/`: API and streaming contracts. `nginx/`, `docker-compose.yml`, and `backend/deployments/` define deployment infrastructure.

Read `backend/AGENTS.md` before backend changes.

## Build, Test, and Development Commands

Use Go 1.25+ per `backend/go.mod`; CI uses Go 1.27 and Node 20.

Run these in `backend/`:

- `go build ./cmd/joblens` / `go run ./cmd/joblens`: build/start the main service.
- `go vet ./... && go test ./...`: backend CI checks.
- `go test -race -short ./...`: race checks with live integration cases skipped.

Run these in `frontend/`:

- `npm ci && npm run dev`: install locked dependencies and start Vite.
- `npm run test:unit && npm run build`: run Vitest, TypeScript checks, and production bundling.

From the repository root, `docker compose up -d --build` builds and starts the stack.

## Coding Style & Naming Conventions

Format Go with `gofmt` (tabs); `make fmt` and `make lint` run formatting and `golangci-lint`. Keep Go package names lowercase and backend comments in Chinese. Follow frontend two-space indentation, single quotes, and semicolon-free TypeScript. Use `PascalCase.vue` components and `useThing.ts` composables. No frontend lint/formatter script is configured.

## Testing Guidelines

Use Go's `testing` framework with `*_test.go`/`TestThing`, and Vitest with `src/**/*.spec.ts`. Preserve golden fixtures when changing streaming behavior. Elasticsearch integration tests can exit successfully without running when unavailable; inspect output. Run Playwright via `npx playwright test` in `frontend/`, with Chromium installed and a configured `E2E_BACKEND_TARGET`. No numeric coverage threshold is configured.

## Commit & Pull Request Guidelines

Follow history's `type(scope): description` convention, such as `fix(vizapi): enforce authorization windows`; Chinese descriptions are common. Keep changes focused. Include the problem, behavior changes, linked issues, validation results, and screenshots for UI changes. Update affected contracts.

## Configuration Tips

Set `TAP_MANAGEMENT_API_URL` and `TAP_SERVICE_REGISTRY_URL` before Compose startup. Set `VITE_BACKEND_PROXY_TARGET` for local frontend proxying. Keep credentials in ignored `.env` files or masked CI variables.
