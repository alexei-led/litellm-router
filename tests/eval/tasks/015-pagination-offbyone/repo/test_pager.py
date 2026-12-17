import unittest

from pager import page


class PagerTest(unittest.TestCase):
    def test_first_page(self):
        self.assertEqual(page(["a", "b", "c", "d", "e"], 1, 3), ["a", "b", "c"])

    def test_second_page(self):
        self.assertEqual(page(["a", "b", "c", "d", "e"], 2, 3), ["d", "e"])


if __name__ == "__main__":
    unittest.main()
