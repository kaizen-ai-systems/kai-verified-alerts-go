# Kai · Verified SQL reports and scheduled threshold alerts in Go

Run an order count with **zero LLM calls at runtime**. This starter saves SQL, verifies that exact draft, then runs it with verification required. An optional daily alert checks whether the count exceeds 100.

## Run the report

Use Go 1.21+, a [Kaizen](https://www.kaizenaisystems.com) dashboard API key and a connected read-only source with an `orders` table. Each live run saves a new query and uses query quota. Review the SQL in [main.go](main.go) before running it.

```sql
SELECT COUNT(*) AS total FROM orders
```

```sh
go mod download
cp .env.example .env
```

Set `KAIZEN_API_KEY` and `KAIZEN_SOURCE_ID` in your private `.env`. Leave `WEBHOOK_ENDPOINT_ID` empty for a report only. Set `KAIZEN_API_BASE_URL` only for a trusted alternative endpoint.

Go reads exported variables. In Bash or Zsh, load the file you just edited and run the CLI.

```sh
set -a
. ./.env
set +a
go run .
```

Look for the saved query ID and a verified report with `total`. Both verification and execution send the draft's SQL digest. A missing digest stops verification. A concurrent edit returns `409 sql_changed`. Review the new SQL before verifying again.

## Try a scheduled alert

**This creates a real daily schedule.** Use an enabled test webhook endpoint. Supply its ID from the dashboard, keeping the same shell open.

```sh
WEBHOOK_ENDPOINT_ID='your-test-endpoint-id' go run .
```

The CLI prints the alert ID, evaluates `total > 100` once with delivery disabled and requests a pause even if evaluation fails. It checks that the returned ID matches and the status is `paused`. The saved query and paused rule remain in your account.

**If interrupted or the pause fails, check the schedule immediately.** An active alert may still send webhooks. For 403 or 404, check source ownership, endpoint access and feature availability.

## Test offline

After `go mod download`, run `go vet ./...` and `go test -count=1 -v ./...`. The [E2E suite](main_test.go) uses a local HTTP server and a fake key. It creates no live queries or alerts.

[MIT license](LICENSE) · [Kaizen Go SDK v0.25.0](https://github.com/kaizen-ai-systems/sdk-go/tree/v0.25.0)
