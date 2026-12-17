import pytest

from tools.test_support.loopback import block_network  # noqa: F401

pytest.register_assert_rewrite("adapter_test_support")
from adapter_test_support import modules, proxy_case, proxy_loop, wire  # noqa: E402, F401
