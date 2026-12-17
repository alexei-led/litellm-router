from argparse import ArgumentParser

parser = ArgumentParser()
parser.add_argument("--format", choices=("plain", "json"), default="json")
parser.add_argument("--case", choices=("upper", "lower"), default="lower")
