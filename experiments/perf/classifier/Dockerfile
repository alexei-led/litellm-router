FROM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
WORKDIR /repo
COPY go.mod go.sum ./src/service/
COPY internal ./src/service/internal
WORKDIR /repo/experiments/perf/classifier
RUN --mount=from=probe,target=/repo/experiments/perf/classifier \
    CGO_ENABLED=0 GOTOOLCHAIN=local go build -mod=readonly -trimpath -o /classifier-perf .
FROM scratch
COPY --from=build /classifier-perf /classifier-perf
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
USER 65532:65532
ENTRYPOINT ["/classifier-perf"]
