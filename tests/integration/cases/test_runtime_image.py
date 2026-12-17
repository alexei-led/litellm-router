def test_router_image_contains_ca_bundle(gateway):
    """The scratch image must supply trust roots for HTTPS classifiers."""
    gateway.compose(
        "exec",
        "-T",
        "router-1",
        "/busybox",
        "grep",
        "-q",
        "^-----BEGIN CERTIFICATE-----$",
        "/etc/ssl/certs/ca-certificates.crt",
    )
