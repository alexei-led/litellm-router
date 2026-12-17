import unittest
from datetime import datetime, timedelta, timezone

from bucketing import hour_bucket


class BucketTest(unittest.TestCase):
    def test_offset_is_converted(self):
        when = datetime(2024, 1, 1, 1, 30, tzinfo=timezone(timedelta(hours=2)))
        self.assertEqual(hour_bucket(when), "2023-12-31T23:00:00Z")


if __name__ == "__main__":
    unittest.main()
