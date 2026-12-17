"""Sanitized fixture diagnostics, separate from the R1 gate CSV schema."""

import errno
import json
import subprocess
import time

ERROR_TYPES = frozenset(
    {
        "api_error",
        "authentication_error",
        "invalid_request_error",
        "not_found_error",
        "overloaded_error",
        "permission_error",
        "rate_limit_error",
        "request_too_large",
        "timeout_error",
        "service_unavailable_error",
    }
)
SOCKET_ERRORS = frozenset({"ECONNREFUSED", "ECONNRESET", "EPIPE", "ETIMEDOUT"})
NETSTAT = """
with open('/proc/net/netstat') as f:
    lines = [line.split() for line in f if line.startswith('TcpExt:')]
fields = dict(zip(*lines, strict=True))
with open('/proc/sys/net/core/somaxconn') as f:
    info = {'somaxconn': int(f.read())}
info.update({name: int(fields[name]) for name in ('ListenOverflows', 'ListenDrops')})
with open('/proc/sys/net/ipv4/ip_local_port_range') as f:
    info['ephemeral_port_range'] = list(map(int, f.read().split()))
with open('/proc/sys/net/ipv4/tcp_tw_reuse') as f:
    info['tcp_tw_reuse'] = int(f.read())
with open('/proc/net/sockstat') as f:
    tcp = next(line.split()[1:] for line in f if line.startswith('TCP:'))
info['tcp_sockets'] = {key: int(value) for key, value in zip(tcp[::2], tcp[1::2], strict=True)}
"""


def classify_body(media, body):
    if not body:
        return "empty"
    media = media.split(";", 1)[0].strip().lower()
    if media == "application/json" or media.endswith("+json"):
        if len(body) <= 65536:
            try:
                result = json.loads(body)
            except (ValueError, UnicodeError, RecursionError):
                return "invalid_json"
            error = result.get("error") if isinstance(result, dict) else None
            kind = error.get("type") if isinstance(error, dict) else None
            if isinstance(kind, str) and kind in ERROR_TYPES:
                return kind
        return "json_other"
    return {"text/html": "html", "text/plain": "text", "text/event-stream": "sse"}.get(
        media, "other"
    )


def response_error(slot, reply, status):
    emitter = reply.headers.get("x-r1-emitter")
    replica = reply.headers.get("x-fixture-proxy")
    return {
        "slot": slot,
        "status": status,
        "http_status": reply.status_code,
        "emitter": emitter if emitter in ("ingress", "litellm") else "unknown",
        "replica": replica if replica in ("litellm-1", "litellm-2") else None,
        "body_class": classify_body(
            reply.headers.get("content-type", ""), reply.content
        ),
    }


def transport_error(slot, error):
    cause = error
    os_error = None
    for _ in range(8):
        if cause is None:
            break
        if (
            isinstance(cause, OSError)
            and cause.errno is not None
            and (name := errno.errorcode.get(cause.errno)) in SOCKET_ERRORS
        ):
            os_error = name
            break
        cause = cause.__cause__ or cause.__context__
    return {
        "slot": slot,
        "status": type(error).__name__,
        "http_status": None,
        "emitter": "unknown",
        "body_class": "no_response",
        "socket_error": os_error,
    }


def window_counts(rows, origin, rate, count):
    started = completed = successful = 0
    duration = count * 1_000_000_000 // rate
    for row in rows:
        scheduled = (int(row[0]) - int(rows[0][0])) * 1_000_000_000 // rate
        start = scheduled + row[5]
        started += start < duration
        if start + row[6] < duration:
            completed += 1
            successful += row[7] == 200
    return {
        "rate": rate,
        "scheduled": count,
        "origin_ns": origin,
        "window_end_ns": origin + duration,
        "started_by_end": started,
        "completed_by_end": completed,
        "http_200_by_end": successful,
        "completed_after_end": len(rows) - completed,
        "outstanding_at_end": started - completed,
    }


def fixture_snapshot(compose, env):
    snapshot = {}
    for service, port in (("ingress", 8080), ("fake-provider", 8000)):
        script = (
            "import json, urllib.request\n"
            + NETSTAT
            + f"""
with urllib.request.urlopen('http://127.0.0.1:{port}/_fixture/r1-stats', timeout=2) as response:
    info.update(json.load(response))
print(json.dumps(info))
"""
        )
        start = time.monotonic_ns()
        try:
            values = json.loads(
                compose(
                    env,
                    "exec",
                    "-T",
                    service,
                    "python",
                    "-c",
                    script,
                    capture=True,
                )
            )
        except (subprocess.CalledProcessError, ValueError) as error:
            values = {"probe_error": type(error).__name__}
        snapshot[service] = {
            "probe_start_ns": start,
            "probe_end_ns": time.monotonic_ns(),
            **values,
        }
    return snapshot
