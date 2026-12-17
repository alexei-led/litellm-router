# LiteLLM model router

A quick question and a difficult debugging task can need different models in the same session. Send `router/auto` to `/v1/messages`. The gateway selects a model and effort for each turn. Clients need no plugin.

![LiteLLM uses one alias to select different models for simple and difficult turns.](docs/img/readme-overview.svg)

## Try it locally

Use Docker Compose with the simulated provider and classifier. Reserve the `router-local` project first. Do not use real credentials.

```sh
cd deploy/compose
./scripts/init.sh
docker compose up --build --wait --wait-timeout 180
docker compose port ingress 8080
```

The last command shows the loopback address. Keep `.env` with its database volume. See [local tests and shutdown](deploy/compose/README.md#start-and-stop).

## Use an existing gateway

[Install the router](docs/guide/install.md) on LiteLLM 1.109.0 or later. Chat Completions and Responses bypass routing. If the sidecar is unavailable, LiteLLM tries the alias default. The provider can still reject the request.

[Documentation](docs/README.md) · [Development](CONTRIBUTING.md) · [Apache License 2.0](LICENSE)
