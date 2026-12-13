# BE-MieAyam

Backend service for POS Mie Ayam Pak De Surya.

## Run

Configure PostgreSQL and credentials before starting:

```bash
export DATABASE_URL="postgres://user:password@localhost:5432/mieayam?sslmode=disable"
export AUTH_SECRET="replace-with-at-least-32-random-characters"
export ADMIN_USERNAME="admin"
export ADMIN_PASSWORD="use-a-strong-admin-password"
export CASHIER_USERNAME="kasir"
export CASHIER_PASSWORD="use-a-strong-cashier-password"
export APP_ADDR=":8080"
export UPLOAD_DIR="uploads"
export CORS_ORIGIN="http://localhost:5173"
go run ./cmd/api
```

On first startup, the service creates admin and cashier accounts from their respective environment variables. Existing accounts are not overwritten by environment changes. Keep secrets out of source control and use HTTPS in production.

## Authentication

- `POST /api/admin/login`: admin login; token protects product mutations.
- `POST /api/cashier/login`: separate cashier login; token is accepted only by cashier endpoints.
- Both token types expire after 12 hours. Do not embed credentials or a permanent secret in the Android app.

## Product API

- `GET /api/products`: list active products. Add `?all=true` to include inactive products; optional `?category=...`.
- `POST /api/products`, `PUT /api/products/{id}`, `DELETE /api/products/{id}`: admin-only product management.
- `GET /api/products/{id}`: product detail.
- `POST /api/products/{id}/image`: upload JPG/PNG image using multipart field `image`, max 5 MB.
- `GET /uploads/{filename}`: serve uploaded product images.
- `GET /api/health`: application and database health.

## Transaction sync v1

Cashier token required: `POST /api/transactions/sync`. Request accepts 1–100 transactions per batch. Each transaction is validated independently and receives a result. Retrying the same transaction ID with an identical payload returns `already_synced`; reusing the ID with a different payload returns `IDEMPOTENCY_CONFLICT`. Product IDs must exist (active or inactive). Item name and price are stored as historical snapshots.

Example request:

```json
{
  "transactions": [{
    "id": "local-1734171330000-k8m2qz",
    "createdAt": "2026-12-14T10:15:30.000Z",
    "items": [{"productId":"12","name":"Mie Ayam Original · Normal","unitPrice":17000,"quantity":2}],
    "subtotal":34000,
    "total":34000,
    "paymentMethod":"cash",
    "amountReceived":50000,
    "change":16000
  }]
}
```

Persist and back up PostgreSQL and `UPLOAD_DIR`. Use UTC timestamps in API payloads; business reporting should use `Asia/Jakarta`.
