# Local router stack

Use only synthetic requests and credentials. The simulated provider stores up to 256 bodies. Only ingress publishes a host port. It replaces identity headers and alternates between two replicas. The stack blocks outbound connections at runtime.

## Start and stop

Reserve `router-local` for these tests. The first build needs the [base images](compose.yaml) and pinned Go modules. Use Bash, OpenSSL, Docker Compose and uv.

From `deploy/compose/`:

```sh
./scripts/init.sh &&
docker compose up --build --wait --wait-timeout 180 &&
docker compose port ingress 8080 &&
uv run --no-project --with pytest pytest -q -s -rs tests
```

The port command shows `127.0.0.1:<port>`. The [smoke tests](tests/) must pass.

Keep `.env` with its Postgres volume. A new file cannot change an existing database password. Stop the stack with `docker compose down`. Do not add `-v`. It deletes keys, teams and spend.

For a parallel stack, use a separate project, volume and `.env`. Set distinct `PROXY_1_SUBNET`, `PROXY_1_ADDRESS`, `PROXY_2_SUBNET` and `PROXY_2_ADDRESS` values.

## Fixture controls

The [provider API](fake_provider/provider.py) accepts requests only on the backend network.

| Control | Result |
| --- | --- |
| [`fake_provider/script.json`](fake_provider/script.json) | The file sets the defaults for `status`, `text`, `delay_ms` and `usage` for legs `A`, `B` and `C`. |
| `GET /_fixture/records` | The provider returns the current cursor and an empty list. |
| `GET /_fixture/records?after=<cursor>` | The provider returns the current cursor and newer records. For an expired cursor, it returns HTTP 409. |
| `POST /_fixture/script` | The provider replaces the overrides, clears the records and returns the current cursor. It accepts synthetic `thinking` and `sse_error` overrides. An empty object (`{}`) restores the file defaults. |
| `POST /_fixture/release` | The provider releases a gated reply or a terminal server-sent event (SSE). |

Each [classifier stub](classifier/classifier.py) returns `medium` after `CLASSIFIER_DELAY_MS` (default 150 ms). The [integration suite](../../tests/integration/README.md) uses a simulated provider pair. This does not establish real provider compatibility.

**NOT CHECKED:** Enterprise-free image, production ingress and disconnect forwarding, gateway hooks and policies, real providers and classifiers, production streamed settlement, and R1 performance.
