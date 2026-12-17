FROM busybox:1.38.0-musl@sha256:80e38f9a1b39188b8bdb28879178edb322a4402b081a9aedda1924609decd6f6 AS tools
FROM python:3.15.3-slim@sha256:b70a7fb3e60ceaf202ec9643be7d05cfddd334840ec58c54cda64242d743e41d
COPY --from=tools /bin/busybox /bin/busybox
# Docker only publishes ports for a non-internal network. Remove its default
# route before binding, then drop root and all capabilities.
ENTRYPOINT ["sh", "-ec", "/bin/busybox ip route del default; exec setpriv --no-new-privs --bounding-set=-all --reuid=65532 --regid=65532 --clear-groups python -B /fixture/ingress.py"]
