# Classifier latency measurement

The `classifier-perf` command sends 20 synthetic requests to each of the catalog's default jev and ollama client configurations. It prints every latency and the nearest-rank p50, p95 and maximum. Call 1 is the cold call. It stops at the first error; the HTTP wrapper prevents classifier retries. It does not print credentials or response bodies.

Build from the repository root:

```sh
docker build --build-context probe=experiments/perf/classifier \
  -f experiments/perf/classifier/Dockerfile -t classifier-perf-local src/service
```

Run only with an owner-approved provider request budget. Mount a file containing only the Jev key (no `TYPESAFE_API_KEY=` prefix) at `/run/secrets/TYPESAFE_API_KEY`, read-only. Keep the file outside the repository and make it readable only by the container's UID 65532 and authorized operators. Ollama must be reachable at `host.docker.internal:11434`. The command sends the Ollama connection to that host inside the container. Do not publish ports.

Pass `idle` as the container argument to measure the first ask after ten minutes without user requests. A separate load call gives Ollama 30 seconds before each window so model loading does not consume the normal priming timeout. The baseline sends no idle probes. The second window uses the router's idle probe, which sets Ollama model residency. First asks use the normal client timeout and report latency, outcome and connection reuse. A first-ask timeout counts as a result, not a retry. Any other error stops the run. Load calls, priming calls, probes and first asks share the 20-request cap per client.

The experiment has its own Go module. It uses the local service module for the classifier client and is not built into the router. The reported latencies include network, classification and response parsing; they are not a complete router latency measurement.
