# Tomato Live

Go backend for order dispatch and live tracking. This initial milestone provides HTTP infrastructure, PostgreSQL and Redis connectivity, structured logging, graceful shutdown and a CI workflow. Business routes, migrations, authentication and dispatch workers are pending.

## Local stack

Start a Docker engine. On macOS with Colima, run `colima start`. From this directory run

```sh
docker-compose -f deployments/docker-compose.yml up -d --build --wait
./scripts/smoke.sh
```

Use `docker compose` in place of `docker-compose` if using the Docker CLI plugin. All published ports bind to loopback. The Compose credentials are for local development only.

[Swagger UI](http://localhost:8080/docs) loads assets from jsDelivr. [OpenAPI JSON](http://localhost:8080/openapi.json) works offline. The spec currently lists only implemented probes and metrics.

- `/healthz` checks whether the process can respond.
- `/readyz` returns 503 if either database cannot respond within the shared two-second budget.
- `/metrics` exposes Prometheus runtime and process metrics.

Stop the stack with `docker-compose -f deployments/docker-compose.yml down`. PostgreSQL data stays in the named volume.

## Run Go directly

With Go 1.27.5 or later, start only the dependencies on a clean stack.

```sh
docker-compose -f deployments/docker-compose.yml up -d --wait postgres redis
set -a
. ./.env.example
set +a
go run ./cmd/server
```

The server reads environment variables directly. Set HTTP_ADDR to 127.0.0.1:8080 for local-only host access. API and all modes currently start the same HTTP process. Worker-only mode explicitly fails until dispatch is implemented.

## Checks

```sh
go mod verify
go vet ./...
go test -race -cover ./...
```

CI also checks formatting, builds the container and runs the smoke script against both dependencies. Deployment automation is pending provider selection.
