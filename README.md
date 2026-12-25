# Core Application: Modular Monolith Framework

A production-ready **Go** framework designed for building scalable, multi-tenant modular monoliths. This repository provides a contract-first development workflow with advanced identity management and type-safe persistence.

## Key Capabilities

- **Contract-First API**: Automated code generation for Go (server) and TypeScript (Axios client) via OpenAPI.
- **Ory Kratos** (supporting MFA and native multi-tenancy).
- **Enterprise Multi-tenancy**: Subdomain-based isolation with built-in **Reseller support** (`IsActingReseller`) for hierarchical account management.
- **Type-Safe Persistence**: SQLC-driven database layer for high-performance, compile-time safe PostgreSQL operations.

---

## Getting Started

### 1. Environment Setup

The application requires a specific logging structure and a running PostgreSQL instance.

```bash
# Setup log directory
sudo mkdir -p /app/log && sudo chown $(whoami) /app/log && sudo chmod 750 /app/log

# Launch Infrastructure
make postgresup

```

### 2. Toolchain Installation

Ensure your local environment has the following generators:

- **Database**: `brew install sqlc`
- **API**: `npm install openapi-typescript-codegen -g` and `brew install yq@3`

### 3. Repository Structure

For full-stack synchronization, the backend (`core-lib`) and frontend (`core-fe-lib`) should be sibling directories to allow the OpenAPI generator to populate both libraries simultaneously.

```text
.
├── api/                # OpenAPI specs & generated handlers
├── cmd/                # Application entry points
├── internal/           # Private server & test logic
├── pkg/
│   ├── core/           # Domain logic (DB, Services, API)
│   └── shared/         # Cross-cutting concerns (Auth, Email, File)
└── docker/             # Kratos & Postgres configurations

```

---

## Development Workflow

### API Evolution

Modify your OpenAPI definitions, then synchronize the entire stack:

```bash
make openapi

```

This updates the Go server code in `api/openapi` and the Axios client in `../core-fe-lib/lib/openapi`.

### Database Migrations

We use **Goose** for versioned migrations. After updating SQL files, generate type-safe Go code:

```bash
make sqlc

```

---

## Read a mailbox (`pkg/shared/mailer/mailinbox`)

1. List the folders with `mailinbox.Folders`, and let a person choose one.
2. Write a `Store` (position and seen hashes, kept 30 days) and a `Handler`.
3. Call `mailinbox.Read` every minute, under a lock: never two at once on one `Store`.

| Limit | |
| --- | --- |
| An email | 25 MB; a larger one is handed over with `TooLarge`, without its content |
| A handler that fails on an email | 5 tries, 1 minute each; then the email is given up and `Read` says so |
| A handler that answers `ErrLater` (its service is down) | no limit: `Read` stops there, the next one starts with the same email |
| `Read`, `Folders` | 10 minutes, 1 minute |
| Host, user, folder | 255 characters |

> Note: a stop between `Claim` and `MarkSeen` hands the same email over again. Tell it by `MessageID`.

## Technical Specifications

| Feature           | Implementation                                        |
| ----------------- | ----------------------------------------------------- |
| **Web Framework** | Gin (Go)                                              |
| **Database**      | PostgreSQL, Goose for migration                       |
| **Observability** | OpenTelemetry + zerolog                               |
| **Auth Patterns** | RBAC (Admin, SuperAdmin, Customer), MFA, Social Login |
| **Testing**       | Testcontainers for isolated integration tests         |

## Release Management

Automated versioning is handled via the Makefile:

```bash
make release VERSION=v1.0.0 NOTES="Description of changes"

```

## License

Distributed under the **GNU Affero General Public License v3.0** ([LICENSE](LICENSE)). A commercial licence is available from CTO Up.
