import unittest

from memo import memoize


class MemoTest(unittest.TestCase):
    def test_keyword_arguments(self):
        calls = []

        @memoize
        def add(value, amount=1):
            calls.append((value, amount))
            return value + amount

        self.assertEqual(add(1, amount=2), 3)
        self.assertEqual(add(1, amount=5), 6)
        self.assertEqual(add(1, amount=2), 3)
        self.assertEqual(len(calls), 2)


if __name__ == "__main__":
    unittest.main()
