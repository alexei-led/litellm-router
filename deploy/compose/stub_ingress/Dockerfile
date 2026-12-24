FROM busybox:1.38.0-musl@sha256:d08c8fa1bd2ff48a2e28bab531d5076edf66eed42730a526557206210ebe529c AS tools
FROM python:3.15.3-slim@sha256:b70a7fb3e60ceaf202ec9643be7d05cfddd334840ec58c54cda64242d743e41d
COPY --from=tools /bin/busybox /bin/busybox
# Docker only publishes ports for a non-internal network. Remove its default
# route before binding, then drop root and all capabilities.
ENTRYPOINT ["sh", "-ec", "/bin/busybox ip route del default; exec setpriv --no-new-privs --bounding-set=-all --reuid=65532 --regid=65532 --clear-groups python -B /fixture/ingress.py"]
