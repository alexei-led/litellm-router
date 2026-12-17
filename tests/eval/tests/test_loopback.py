import socket

import pytest


def test_blocks_non_loopback_dns_and_connect():
    with pytest.raises(AssertionError, match="Non-loopback network access"):
        socket.getaddrinfo("outside.invalid", 80)
    with socket.socket() as client:
        client.settimeout(0.1)
        with pytest.raises(AssertionError, match="Non-loopback network access"):
            client.connect(("192.0.2.1", 80))


def test_allows_loopback_connect():
    with socket.socket() as listener:
        listener.settimeout(1)
        listener.bind(("127.0.0.1", 0))
        listener.listen()
        with socket.create_connection(listener.getsockname(), timeout=1) as client:
            with listener.accept()[0] as server:
                server.settimeout(1)
                client.sendall(b"x")
                assert server.recv(1) == b"x"
