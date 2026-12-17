from argparse import ArgumentParser
from settings import cache_home
import os

parser = ArgumentParser()
parser.add_argument("--cache-home")
args = parser.parse_args()
print(cache_home(args.cache_home, os.environ))
