"""Fail accidental Python network access in the adapter and eval tests."""

import socket
from functools import wraps
from ipaddress import ip_address

import pytest


def require_loopback(host):
    if isinstance(host, bytes):
        host = host.decode("ascii", errors="replace")
    if host == "localhost":
        return
    try:
        address = ip_address(host)
        if (
            address.is_loopback
            or (mapped := getattr(address, "ipv4_mapped", None))
            and mapped.is_loopback
        ):
            return
    except ValueError:
        pass
    raise AssertionError("Non-loopback network access is disabled in this test suite")


def guard(operation, *, method=False):
    @wraps(operation)
    def call(first, *args, **kwargs):
        if method:
            if first.family in {socket.AF_INET, socket.AF_INET6}:
                require_loopback(args[-1][0])  # connect, connect_ex and sendto
        elif first is not None:  # getaddrinfo(None, ...) selects a bind address.
            require_loopback(first)
        return operation(first, *args, **kwargs)

    return call


@pytest.fixture(scope="session", autouse=True)
def block_network():
    with pytest.MonkeyPatch.context() as patch:
        for name in (
            "getaddrinfo",
            "gethostbyname",
            "gethostbyname_ex",
            "gethostbyaddr",
        ):
            patch.setattr(socket, name, guard(getattr(socket, name)))
        for name in ("connect", "connect_ex", "sendto"):
            patch.setattr(
                socket.socket, name, guard(getattr(socket.socket, name), method=True)
            )
        yield
