import json
import unittest

from configerr import ConfigError
from load import load


class LoadTest(unittest.TestCase):
    def test_valid(self):
        self.assertEqual(load('{"a": 1}'), {"a": 1})

    def test_bad_json_keeps_cause(self):
        with self.assertRaises(ValueError) as caught:
            load("{nope}")
        self.assertIsInstance(caught.exception.__cause__, json.JSONDecodeError)
        self.assertIn("line 1", str(caught.exception))


if __name__ == "__main__":
    unittest.main()
