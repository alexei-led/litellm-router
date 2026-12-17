import unittest

from summarize import summarize


class SummarizeTest(unittest.TestCase):
    def test_basic(self):
        self.assertEqual(summarize(["a=1", "b=2"]), {"a": "1", "b": "2"})

    def test_calls_are_independent(self):
        first = summarize(["a=1"])
        second = summarize(["b=2"])
        self.assertEqual(first, {"a": "1"})
        self.assertEqual(second, {"b": "2"})


if __name__ == "__main__":
    unittest.main()
